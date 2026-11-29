package setupstore

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestIdentifiersAndTextRules(t *testing.T) {
	id, err := NewID(PrefixNamespace)
	if err != nil || !ValidID(PrefixNamespace, id) || ValidID(PrefixBinding, id) || len(id) != 25 {
		t.Fatal("an issued ID does not validate as its own kind only", id)
	}
	// The last character holds two padding bits: another spelling of the
	// same 128 bits is refused.
	for _, bad := range []string{"ns_", "ns_AAAAAAAAAAAAAAAAAAAAAB", "ns_AAAAAAAAAAAAAAAAAAAAA", "ns_AAAAAAAAAAAAAAAAAAAA+A", "NS_AAAAAAAAAAAAAAAAAAAAAA"} {
		if ValidID(PrefixNamespace, bad) {
			t.Error("accepted", bad)
		}
	}
	for text, want := range map[string]bool{
		"Work": true, "Kundä": true, "Kundé": true, "a b": true, strings.Repeat("ä", 40): true,
		"": false, " Work": false, "Work ": false, "　Work": false, "a‍b": false, "a\tb": false, "�": false, string([]byte{'a', 0xc3}): false, strings.Repeat("x", 81): false,
	} {
		if ValidText(text, MaxLabelBytes) != want {
			t.Errorf("label %q", text)
		}
	}
	if Display("ok") != "ok" || Display("a\xffb\xc3") != `a\xFFb\xC3` {
		t.Error("display escaping")
	}
}

// nativeDirectory is an authored temp directory with its links resolved, so
// a proof from the filesystem root crosses no link of the test host.
func nativeDirectory(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("directory proofs are darwin only")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestNativeProofsRefuseLinksAndRecordIncarnation(t *testing.T) {
	dir := nativeDirectory(t)
	platform := SystemPlatform()
	project := filepath.Join(dir, "project")
	if err := os.Mkdir(project, 0o755); err != nil {
		t.Fatal(err)
	}
	proof, err := platform.Inspect(project)
	if err != nil {
		t.Fatal(err)
	}
	var st syscall.Stat_t
	if syscall.Lstat(project, &st) != nil || proof.Inode != st.Ino || proof.Device != uint64(uint32(st.Dev)) || proof.UID != uint32(os.Getuid()) || proof.Birth.IsZero() || !proof.Local {
		t.Fatal("the proof is not the directory's identity", proof)
	}
	// Same path, new directory: a different incarnation.
	if err := os.Remove(project); err != nil || os.Mkdir(project, 0o755) != nil {
		t.Fatal("recreate")
	}
	again, err := platform.Inspect(project)
	if err != nil || again.Evidence() == proof.Evidence() {
		t.Fatal("a recreated directory kept the old evidence")
	}
	if err := os.Symlink(project, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path string
		want error
	}{
		{filepath.Join(dir, "link"), ErrSymlink},
		{filepath.Join(dir, "link", "below"), ErrSymlink},
		{filepath.Join(dir, "file"), ErrNotDirectory},
		{filepath.Join(dir, "missing"), ErrMissing},
		{filepath.Join(dir, "file", "below"), ErrMissing},
	} {
		if _, err := platform.Inspect(test.path); !errors.Is(err, test.want) {
			t.Error(test.path, err)
		}
	}
}

func TestNativeListingInspectsWithoutFollowing(t *testing.T) {
	dir := nativeDirectory(t)
	platform := SystemPlatform()
	for _, name := range []string{"plain", "repo", "declared", "denied"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.Mkdir(filepath.Join(dir, "repo", ".git"), 0o755)
	os.WriteFile(filepath.Join(dir, "declared", "PROJECT.yml"), []byte("synthetic"), 0o600)
	os.Symlink(filepath.Join(dir, "plain"), filepath.Join(dir, "link"))
	os.WriteFile(filepath.Join(dir, "file"), nil, 0o600)
	if err := os.Chmod(filepath.Join(dir, "denied"), 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(filepath.Join(dir, "denied"), 0o755)
	proof, err := platform.Inspect(dir)
	if err != nil {
		t.Fatal(err)
	}
	children, more, err := platform.List(dir, proof.Evidence(), DirectoryEntries)
	if err != nil || more {
		t.Fatal(err, more)
	}
	byName := map[string]Child{}
	for _, child := range children {
		byName[child.Name] = child
	}
	if len(byName) != 6 || byName["link"].Kind != ChildLink || byName["file"].Kind != ChildOther || !byName["repo"].Git || byName["repo"].ProjectYML ||
		!byName["declared"].ProjectYML || byName["plain"].Git || !byName["denied"].Unreadable || byName["plain"].Unreadable {
		t.Fatal("the listing does not show what lstat shows", byName)
	}
	if _, more, err := platform.List(dir, proof.Evidence(), 2); err != nil || !more {
		t.Fatal("a listing beyond its limit did not say so", err)
	}
	stale := proof.Evidence()
	stale.Inode++
	if _, _, err := platform.List(dir, stale, DirectoryEntries); !errors.Is(err, ErrChanged) {
		t.Fatal("a directory with other evidence was listed", err)
	}
}

func TestRootAndCatalogueRefuseCaseVariantsOnDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Darwin exclusion policy")
	}
	p := newPlatform()
	policy := Policy{StateDirectory: "/Users/example/AID-State", RuntimeDirectory: "/Users/example/AID-Runtime"}
	for _, path := range []string{"~/library", "/system", "/Private/Tmp", "/volumes", "/users/EXAMPLE", "/Users/example/aid-state/child"} {
		if _, _, refusal := CheckRoot(path, p, policy); refusal != RefuseForbiddenLocation {
			t.Errorf("CheckRoot(%q) = %s", path, refusal)
		}
	}
	for _, path := range []string{"/USERS/example/AID-STATE", "/Users/example/aid-runtime/child"} {
		if _, _, refusal := CheckCatalogue(path, p, policy); refusal != RefuseAIDOwned {
			t.Errorf("CheckCatalogue(%q) = %s", path, refusal)
		}
	}
}

func TestCatalogueRefusesAliasOfAIDAncestor(t *testing.T) {
	p := newPlatform()
	policy := Policy{StateDirectory: "/Users/example/state"}
	p.dir(policy.StateDirectory, 200)
	p.dir("/Users/example/alias", 200)
	child := "/Users/example/alias/child"
	p.dir(child, 201)
	if _, _, refusal := CheckCatalogue(child, p, policy); refusal != RefuseAIDOwned {
		t.Fatal("catalogue admitted through aliased state directory", refusal)
	}
}
