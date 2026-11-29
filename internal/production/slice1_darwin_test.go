//go:build darwin && cgo

package production

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallChecksExistingStateACL(t *testing.T) {
	w := newWorld(t)
	opts := Options{Command: "install", Bundle: w.bundle(revA), Path: w.tools, PathSet: true, Mode: "none"}
	addFixtureACL(t, w.h.Paths.State, "everyone allow list")
	if err := w.runOpts(opts); err == nil || !strings.Contains(err.Error(), "existing state directory is unsafe") {
		t.Fatalf("install with read grant: %v", err)
	}
	if err := exec.Command("/bin/chmod", "-N", w.h.Paths.State).Run(); err != nil {
		t.Fatal(err)
	}
	addFixtureACL(t, w.h.Paths.State, "everyone deny delete")
	if err := w.runOpts(opts); err != nil {
		t.Fatalf("install with deny-only ACL: %v", err)
	}
}

func TestSlice1NativeACLAllowsDenyOnlyAndRejectsOrClearsAllowGrants(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.base, "acl-stage")
	mkdir(t, dir, 0700)
	bin := filepath.Join(dir, "aid")
	put(t, bin, []byte("#!/bin/sh\nexit 0\n"), 0700)

	// Baseline: no ACL passes both nativeHasNoAllowACL and trustBinary.
	f, err := os.Open(bin)
	if err != nil {
		t.Fatal(err)
	}
	if !nativeHasNoAllowACL(f) {
		f.Close()
		t.Fatal("baseline file without ACL rejected")
	}
	f.Close()
	if err := w.op.trustBinary(bin); err != nil {
		t.Fatalf("baseline trustBinary failed: %v", err)
	}

	// Benign macOS DENY-only ACL (like Finder's everyone deny delete) is permitted.
	if out, err := exec.Command("/bin/chmod", "+a", "everyone deny delete", dir).CombinedOutput(); err != nil {
		t.Skipf("filesystem does not support ACLs (%v: %s)", err, string(out))
	}
	defer func() { _ = exec.Command("/bin/chmod", "-N", dir).Run() }()
	df, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !nativeHasNoAllowACL(df) {
		df.Close()
		t.Fatal("benign deny-only ACL was rejected")
	}
	df.Close()
	if err := w.op.trustBinary(bin); err != nil {
		t.Fatalf("trustBinary rejected binary under deny-only dir ACL: %v", err)
	}

	// An ALLOW write grant on the executable must be rejected by both nativeHasNoAllowACL and trustBinary.
	if out, err := exec.Command("/bin/chmod", "+a", "everyone allow write", bin).CombinedOutput(); err != nil {
		t.Fatalf("chmod +a allow failed: %v: %s", err, string(out))
	}
	defer func() { _ = exec.Command("/bin/chmod", "-N", bin).Run() }()
	bf, err := os.Open(bin)
	if err != nil {
		t.Fatal(err)
	}
	if nativeHasNoAllowACL(bf) {
		bf.Close()
		t.Fatal("ALLOW write ACL was accepted by nativeHasNoAllowACL")
	}
	bf.Close()
	if err := w.op.trustBinary(bin); err == nil {
		t.Fatal("trustBinary accepted executable with ALLOW write ACL")
	}

	// nativeClearACL strips the ALLOW grant so subsequent checks succeed.
	bf, err = os.Open(bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := nativeClearACL(bf); err != nil {
		bf.Close()
		t.Fatalf("nativeClearACL failed: %v", err)
	}
	if !nativeHasNoAllowACL(bf) {
		bf.Close()
		t.Fatal("nativeHasNoAllowACL failed after nativeClearACL")
	}
	bf.Close()
	if err := w.op.trustBinary(bin); err != nil {
		t.Fatalf("trustBinary failed after clearing ACL: %v", err)
	}

	// readDefinition must reject an existing LaunchAgent plist carrying an ALLOW write ACL.
	w.install()
	dashPlist := w.h.Paths.Definition(Dashboard)
	if out, err := exec.Command("/bin/chmod", "+a", "everyone allow write", dashPlist).CombinedOutput(); err != nil {
		t.Fatalf("chmod +a on plist failed: %v: %s", err, string(out))
	}
	defer func() { _ = exec.Command("/bin/chmod", "-N", dashPlist).Run() }()
	if _, _, err := w.op.readDefinition(Dashboard, dashPlist); err == nil {
		t.Fatal("readDefinition accepted LaunchAgent plist with ALLOW write ACL")
	}
}

func TestOperatorAndEpochRejectACLGrants(t *testing.T) {
	w := newWorld(t)
	w.install()
	epoch := filepath.Join(w.h.Paths.State, "control", "supervisor.json")
	addFixtureACL(t, epoch, "everyone allow read")
	if _, _, err := w.op.readEpoch(); err == nil {
		t.Fatal("accepted epoch with an ACL grant")
	}

	release := w.spec(Dashboard).Release
	source := filepath.Join(release, "bin", "aid")
	current := filepath.Join(w.h.Paths.Runtime, "operator", "aid")
	old := w.bytes(current)
	addFixtureACL(t, source, "everyone allow write")
	if err := w.op.promoteOperator(release); err == nil {
		t.Fatal("promoted operator from ACL-granted source")
	}
	addFixtureACL(t, current, "everyone allow write")
	for _, data := range [][]byte{old, []byte("replacement")} {
		if _, err := w.op.promoteOperatorBytes(data, false); err == nil {
			t.Fatal("accepted current operator with an ACL grant")
		}
	}
	if !bytes.Equal(old, w.bytes(current)) || exists(current+".previous") {
		t.Fatal("operator refusal replaced the current or previous entry")
	}
}

func TestExternalBundleAcceptsReadGrantsAndRefusesWriteGrants(t *testing.T) {
	for _, name := range []string{"manifest.json", "bin/aid", "bin"} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			bundle := w.bundle(revA)
			target := filepath.Join(bundle, name)
			addFixtureACL(t, target, "everyone allow readattr")
			before := fixtureACLEntries(t, target)
			if _, err := w.op.verifyBundle(t.Context(), bundle); err != nil {
				t.Fatalf("read-only ACL: %v", err)
			}
			if before != fixtureACLEntries(t, target) {
				t.Fatal("verification changed the external ACL")
			}
			addFixtureACL(t, target, "everyone allow writeattr")
			if _, err := w.op.verifyBundle(t.Context(), bundle); err == nil {
				t.Fatal("verified bundle with write grant")
			}
		})
	}
}
