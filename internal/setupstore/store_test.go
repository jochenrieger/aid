package setupstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/state"
)

// Everything below is synthetic: an injected platform, injected catalogue
// rows and an in-memory document. No test reads a real home, catalogue or
// state directory.

const testHost = "synthetic-host"

var testBirth = time.Date(2025, 3, 1, 10, 0, 0, 123456789, time.UTC)

type fakeDir struct {
	proof           Proof
	err             error
	children        []Child
	git, projectYML bool
}

// fakePlatform proves only the directories it was given.
type fakePlatform struct {
	mu   sync.Mutex
	uid  uint32
	home string
	dirs map[string]*fakeDir
	// inspect runs before each Inspect: a test moves the clock with it.
	inspect func(path string)
	// list runs before each List and markers before each InspectMarkers.
	list, markers func(path string)
}

func newPlatform() *fakePlatform {
	return &fakePlatform{uid: 501, home: "/Users/example", dirs: map[string]*fakeDir{}}
}

// dir adds a directory of the user on device 1.
func (p *fakePlatform) dir(path string, inode uint64) *fakeDir {
	p.mu.Lock()
	defer p.mu.Unlock()
	d := &fakeDir{proof: Proof{Device: 1, Inode: inode, Birth: testBirth, UID: p.uid, Perm: 0o755, Local: true}}
	p.dirs[path] = d
	return d
}

func (p *fakePlatform) UID() uint32           { return p.uid }
func (p *fakePlatform) Home() (string, error) { return p.home, nil }
func (p *fakePlatform) Inspect(path string) (Proof, error) {
	if p.inspect != nil {
		p.inspect(path)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	d, ok := p.dirs[path]
	if !ok {
		return Proof{}, ErrMissing
	}
	return d.proof, d.err
}
func (p *fakePlatform) List(path string, expect Evidence, limit int) ([]Child, bool, error) {
	if p.list != nil {
		p.list(path)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	d, ok := p.dirs[path]
	if !ok || d.err != nil || d.proof.Evidence() != expect {
		return nil, false, ErrChanged
	}
	if len(d.children) > limit {
		return slices.Clone(d.children[:limit]), true, nil
	}
	return slices.Clone(d.children), false, nil
}
func (p *fakePlatform) InspectMarkers(path string) (Proof, bool, bool, error) {
	if p.markers != nil {
		p.markers(path)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if d, ok := p.dirs[path]; ok {
		return d.proof, d.git, d.projectYML, d.err
	}
	return Proof{}, false, false, ErrMissing
}

// child lists a subdirectory that is also provable by path.
func (p *fakePlatform) child(parent, name string, inode uint64) Child {
	d := p.dir(parent+"/"+name, inode)
	return Child{Name: name, Kind: ChildDirectory, UID: d.proof.UID, Device: d.proof.Device, Inode: inode, Birth: testBirth}
}

// memoryFile is a Persistence with injected faults.
type memoryFile struct {
	data     []byte
	exists   bool
	loadErr  error
	fail     error
	replaced int
}

func (m *memoryFile) Load() ([]byte, bool, error) { return m.data, m.exists, m.loadErr }
func (m *memoryFile) Replace(content []byte) error {
	m.replaced++
	if errors.Is(m.fail, state.ErrNamesUncertain) {
		m.data, m.exists = append([]byte{}, content...), true
	}
	if m.fail != nil {
		return m.fail
	}
	m.data, m.exists = append([]byte{}, content...), true
	return nil
}

type fixture struct {
	platform *fakePlatform
	records  Records
	now      time.Time
	file     *memoryFile
	store    *Store
}

const (
	testRoot      = "/Users/example/dev"
	testCatalogue = "/Users/example/Library/Application Support/catalogue"
	testState     = "/Users/example/Library/Application Support/ai-dashboard"
)

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{platform: newPlatform(), now: time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC), file: &memoryFile{}}
	f.platform.dir(testRoot, 100)
	f.platform.dir(testCatalogue, 900)
	f.reopen()
	return f
}

func (f *fixture) config() Config {
	return Config{HostID: testHost, Platform: f.platform, Policy: Policy{StateDirectory: testState, TempDirectory: "/private/var/folders/xy/T"},
		Running: Running{Mode: ModeExternal, CatalogueDirectory: testCatalogue}, Records: func() Records { return f.records }, Now: func() time.Time { return f.now }}
}

func (f *fixture) reopen() { f.store = Open(f.file, f.config()) }

func (f *fixture) setRecords(rows ...Record) {
	f.records = Records{Available: true, Version: time.Now().String(), Rows: rows}
}

func record(key, project, path, collection string) Record {
	r := Record{Key: key, Path: path, Collection: collection}
	if project != "" {
		r.ProjectID = &project
	}
	return r
}

// must returns the value of a call that must succeed; a failure panics,
// which fails the test with its stack.
func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func refusalReason(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Reason
	}
	return ""
}

// connected registers the root, stages the running external catalogue and
// simulates startup confirmation. It returns the revision.
func (f *fixture) connected(t *testing.T) uint64 {
	t.Helper()
	view := must(f.store.RegisterRoot(f.store.View().Revision, "~/dev", testRoot, nil))
	view = must(f.store.StageProvider(view.Revision, ModeExternal, &[]string{testCatalogue}[0]))
	f.reopen()
	if err := f.store.ConfirmApplied(); err != nil {
		t.Fatal(err)
	}
	view = f.store.View()
	if view.Setup.AppliedProvider == nil || f.store.ProviderState(*view.Setup) != ProviderInSync {
		t.Fatal("startup did not confirm the running catalogue")
	}
	return view.Revision
}

// candidateFor lists the root and returns the candidate of name.
func (f *fixture) candidateFor(t *testing.T, name string) string {
	t.Helper()
	view := f.store.View()
	listing := must(f.store.List(view.Setup.Workspace.Root.RootID, nil, nil))
	for _, entry := range listing.Entries {
		if entry.Display == name {
			return entry.CandidateID
		}
	}
	t.Fatal("no candidate", name)
	return ""
}

func TestOpenRefusesUnusableDocumentsAndNeverRepairsThem(t *testing.T) {
	valid := `{"version":1,"hostId":"synthetic-host","revision":1,"setup":{"workspace":{"title":null,"root":null},"provider":null,"appliedProvider":null,"bindings":[],"progress":{"lastStep":"workspace"}}}`
	binding := `{"bindingId":"bd_AAAAAAAAAAAAAAAAAAAAAA","producerId":"pr_AAAAAAAAAAAAAAAAAAAAAA","recordKey":"project:a","projectId":null,"path":"/Users/example/dev/a","evidence":{"device":1,"inode":2,"birth":"2025-03-01T10:00:00Z"},"registeredAt":"2026-10-20T09:00:00Z","retired":false}`
	other := strings.Replace(binding, `"project:a"`, `"project:b"`, 1)
	for _, test := range []struct {
		name, data string
		loadErr    error
		reason     names.Reason
	}{
		{"unsafe", "", state.ErrNamesUnsafe, names.ReasonUnsafeFile},
		{"oversize", "", state.ErrNamesOversize, names.ReasonOversize},
		{"unreadable", "", state.ErrNamesUnreadable, names.ReasonUnreadable},
		{"not JSON", "{", nil, names.ReasonMalformed},
		{"unknown member", strings.Replace(valid, `"provider":null`, `"provider":null,"extra":1`, 1), nil, names.ReasonMalformed},
		{"repeated member", strings.Replace(valid, `"provider":null`, `"provider":null,"provider":null`, 1), nil, names.ReasonMalformed},
		{"repeated nested member", strings.Replace(valid, `"title":null`, `"title":null,"title":null`, 1), nil, names.ReasonMalformed},
		{"revision 0", strings.Replace(valid, `"revision":1`, `"revision":0`, 1), nil, names.ReasonMalformed},
		{"duplicate binding ID", strings.Replace(valid, `"bindings":[]`, `"bindings":[`+binding+`,`+strings.Replace(other, `"pr_A`, `"pr_B`, 1)+`]`, 1), nil, names.ReasonMalformed},
		{"two bindings of one record", strings.Replace(valid, `"bindings":[]`, `"bindings":[`+binding+`,`+strings.Replace(binding, `"bd_A`, `"bd_B`, 1)+`]`, 1), nil, names.ReasonMalformed},
		{"malformed ID", strings.Replace(valid, `"bindings":[]`, `"bindings":[`+strings.Replace(binding, `bd_AAAAAAAAAAAAAAAAAAAAAA`, `bd_short`, 1)+`]`, 1), nil, names.ReasonMalformed},
		{"relative path", strings.Replace(valid, `"bindings":[]`, `"bindings":[`+strings.Replace(binding, `/Users/example/dev/a`, `dev/a`, 1)+`]`, 1), nil, names.ReasonMalformed},
		{"external without evidence", strings.Replace(valid, `"provider":null`, `"provider":{"producerId":"pr_AAAAAAAAAAAAAAAAAAAAAA","mode":"external","catalogueDirectory":"/c","catalogueEvidence":null,"rootId":null,"stagedAt":"2026-10-20T09:00:00Z"}`, 1), nil, names.ReasonMalformed},
		{"title with surrounding space", strings.Replace(valid, `"title":null`, `"title":" Mine"`, 1), nil, names.ReasonMalformed},
		{"foreign host", strings.Replace(valid, testHost, "other-host", 1), nil, names.ReasonForeignHost},
		{"newer version", `{"version":4,"anything":true}`, nil, names.ReasonNewerVersion},
	} {
		t.Run(test.name, func(t *testing.T) {
			file := &memoryFile{data: []byte(test.data), exists: test.data != "", loadErr: test.loadErr}
			f := newFixture(t)
			f.file = file
			f.reopen()
			view := f.store.View()
			if view.Available || view.Reason == nil || *view.Reason != test.reason || view.Setup != nil {
				t.Fatal("the document was served", view.Reason)
			}
			if _, err := f.store.SaveWorkspace(0, nil); !errors.Is(err, ErrUnavailable) {
				t.Fatal("an unavailable store took a write", err)
			}
			if file.replaced != 0 || string(file.data) != test.data {
				t.Fatal("an unusable document was touched")
			}
		})
	}
	f := newFixture(t)
	f.file = &memoryFile{data: []byte(strings.Replace(valid, `"bindings":[]`, `"bindings":[`+binding+`,`+strings.Replace(other, `"bd_A`, `"bd_B`, 1)+`]`, 1)), exists: true}
	f.reopen()
	if view := f.store.View(); !view.Available || len(view.Setup.Bindings) != 2 {
		t.Fatal("a valid document was refused", view.Reason)
	}
}

func TestWritesConfirmOnlyAfterTheReplacementAndFreezeWhenUncertain(t *testing.T) {
	f := newFixture(t)
	title := "Studio"
	f.file.fail = errors.New("synthetic failure before the rename")
	if _, err := f.store.SaveWorkspace(0, &title); !errors.Is(err, ErrWriteFailed) {
		t.Fatal("a failed write was not reported", err)
	}
	if view := f.store.View(); view.Revision != 0 || view.Setup.Workspace.Title != nil || !view.Writable {
		t.Fatal("a failed write changed memory or froze the store")
	}
	f.file.fail = state.ErrNamesUncertain
	if _, err := f.store.SaveWorkspace(0, &title); !errors.Is(err, ErrWriteUncertain) {
		t.Fatal("an uncertain write was not reported", err)
	}
	view := f.store.View()
	if view.Writable || view.Reason == nil || *view.Reason != names.ReasonDurabilityUncertain || view.Revision != 1 || *view.Setup.Workspace.Title != title {
		t.Fatal("after an uncertain write the store does not serve what the file shows, frozen")
	}
	f.file.fail = nil
	if _, err := f.store.SaveWorkspace(1, nil); !errors.Is(err, ErrUnavailable) {
		t.Fatal("a write was taken before the store was reopened", err)
	}
	f.reopen()
	if view := f.store.View(); !view.Writable || view.Revision != 1 {
		t.Fatal("reopening did not restore the store")
	}
}

func TestRevisionsAndEqualWrites(t *testing.T) {
	f := newFixture(t)
	title := "Studio"
	view := must(f.store.SaveWorkspace(0, &title))
	if view.Revision != 1 || f.file.replaced != 1 {
		t.Fatal("an accepted write did not advance the revision by one")
	}
	if view = must(f.store.SaveWorkspace(1, &title)); view.Revision != 1 || f.file.replaced != 1 {
		t.Fatal("an equal write changed something")
	}
	if _, err := f.store.SaveWorkspace(0, nil); !errors.Is(err, ErrConflict) {
		t.Fatal("a stale revision was taken", err)
	}
	for _, bad := range []string{"", " Studio", "Studio\n", "a​b", "�", strings.Repeat("x", 161), string([]byte{0xff})} {
		if _, err := f.store.SaveWorkspace(1, &bad); !errors.Is(err, ErrTitleInvalid) {
			t.Fatalf("title %q was taken", bad)
		}
	}
	if view = must(f.store.SaveWorkspace(1, nil)); view.Setup.Workspace.Title != nil {
		t.Fatal("a null title did not reset to the default")
	}
	f.reopen()
	if f.store.View().Revision != 2 {
		t.Fatal("the document did not survive a reopen")
	}
}

func TestRootRegistrationConfirmsTheCanonicalPathAndRecordsEvidence(t *testing.T) {
	f := newFixture(t)
	if _, err := f.store.RegisterRoot(0, "~/dev", "/Users/example/dev/", nil); !errors.Is(err, ErrConfirmMismatch) {
		t.Fatal("an unconfirmed canonical path was registered", err)
	}
	if _, err := f.store.RegisterRoot(0, "~/dev", testRoot, &[]string{"rt_AAAAAAAAAAAAAAAAAAAAAA"}[0]); !errors.Is(err, ErrRootUnknown) {
		t.Fatal("a replacement without a root was taken", err)
	}
	if _, err := f.store.RegisterRoot(0, "~/missing", "/Users/example/missing", nil); refusalReason(err) != RefuseMissing {
		t.Fatal("a missing root was registered", err)
	}
	view := must(f.store.RegisterRoot(0, "~/dev", testRoot, nil))
	root := view.Setup.Workspace.Root
	if root.Path != testRoot || root.Evidence != (Evidence{Device: 1, Inode: 100, Birth: birthText(testBirth)}) || !ValidID(PrefixRoot, root.RootID) {
		t.Fatal("the root was not recorded with its evidence", root)
	}
	if _, err := f.store.RegisterRoot(1, "~/dev", testRoot, nil); !errors.Is(err, ErrRootExists) {
		t.Fatal("a second root was registered", err)
	}
	f.platform.dir("/Users/example/work", 101)
	replaced := must(f.store.RegisterRoot(1, "/Users/example/work", "/Users/example/work", &root.RootID))
	if replaced.Setup.Workspace.Root.RootID == root.RootID {
		t.Fatal("a replacement kept the old root ID")
	}
}

func TestRootAndCatalogueChecks(t *testing.T) {
	p := newPlatform()
	policy := Policy{StateDirectory: testState, RuntimeDirectory: "/Users/example/Library/Application Support/ai-dashboard-runtime", TempDirectory: "/private/var/folders/xy/T"}
	p.dir("/Users/example/dev", 1)
	p.dir("/Users/example/Library/catalogue", 2)
	p.dir("/Users/example/Library/CloudStorage/dev", 3)
	p.dir("/Volumes/Data/dev", 4)
	p.dirs["/Users/example/linked"] = &fakeDir{err: ErrSymlink}
	p.dirs["/Users/example/file"] = &fakeDir{err: ErrNotDirectory}
	p.dirs["/Users/example/denied"] = &fakeDir{err: ErrUnreadable}
	p.dir("/Users/example/shared", 5).proof.Perm = 0o775
	p.dir("/Users/example/other", 6).proof.UID = 502
	p.dir("/Users/example/remote", 7).proof.Local = false
	for _, test := range []struct{ input, canonical, refusal string }{
		{"~/dev", "/Users/example/dev", ""},
		{"/Users/example/dev", "/Users/example/dev", ""},
		{"/Volumes/Data/dev", "/Volumes/Data/dev", ""},
		{"", "", RefusePathInvalid},
		{"dev", "", RefusePathInvalid},
		{"/Users/example/dev/", "", RefusePathInvalid},
		{"/Users/example/./dev", "", RefusePathInvalid},
		{"~other/dev", "", RefusePathInvalid},
		{"/Users/example/de\x00v", "", RefusePathInvalid},
		{"/" + strings.Repeat("x", 1024), "", RefusePathInvalid},
		{"/", "/", RefuseForbiddenLocation},
		{"~", "/Users/example", RefuseForbiddenLocation},
		{"/Users", "/Users", RefuseForbiddenLocation},
		{"~/Library/catalogue", "/Users/example/Library/catalogue", RefuseForbiddenLocation},
		{"~/Library/CloudStorage/dev", "/Users/example/Library/CloudStorage/dev", RefuseForbiddenLocation},
		{"/Volumes", "/Volumes", RefuseForbiddenLocation},
		{"/private/var/folders/xy/T/dev", "/private/var/folders/xy/T/dev", RefuseForbiddenLocation},
		{"/tmp/dev", "/tmp/dev", RefuseForbiddenLocation},
		{"/opt/dev", "/opt/dev", RefuseForbiddenLocation},
		{"~/missing", "/Users/example/missing", RefuseMissing},
		{"~/linked", "/Users/example/linked", RefuseSymlinkComponent},
		{"~/file", "/Users/example/file", RefuseNotDirectory},
		{"~/denied", "/Users/example/denied", RefuseUnreadable},
		{"~/shared", "/Users/example/shared", RefuseWritableByOthers},
		{"~/other", "/Users/example/other", RefuseNotOwned},
		{"~/remote", "/Users/example/remote", RefuseNotLocal},
	} {
		canonical, _, refusal := CheckRoot(test.input, p, policy)
		if canonical != test.canonical || refusal != test.refusal {
			t.Errorf("root %q: %q %q", test.input, canonical, refusal)
		}
	}
	// The catalogue check allows ~/Library and refuses AID's own directories.
	for _, test := range []struct{ input, refusal string }{
		{"~/Library/catalogue", ""},
		{testState, RefuseAIDOwned},
		{testState + "/catalogue", RefuseAIDOwned},
		{policy.RuntimeDirectory, RefuseAIDOwned},
		{"~/linked", RefuseSymlinkComponent},
		{"~/remote", RefuseNotLocal},
		{"~x", RefusePathInvalid},
	} {
		if _, _, refusal := CheckCatalogue(test.input, p, policy); refusal != test.refusal {
			t.Errorf("catalogue %q: %q", test.input, refusal)
		}
	}
	// The unsupported platform proves nothing and reads nothing.
	if _, _, refusal := CheckRoot("/Users/example/dev", Unsupported(), policy); refusal != RefuseNotLocal {
		t.Error("the unsupported platform proved a root", refusal)
	}
}

func TestProviderStagingKeepsTheAppliedRegistration(t *testing.T) {
	f := newFixture(t)
	f.platform.child(testRoot, "site", 201)
	f.setRecords(record("project:site", "site", testRoot+"/site", ""))
	revision := f.connected(t)
	view := f.store.View()
	registered := must(f.store.RegisterRecords(revision, view.Setup.Workspace.Root.RootID, []string{"project:site"}))
	if len(registered.Registered) != 1 {
		t.Fatal("the applied catalogue record was not bound", registered.Skipped)
	}
	view, revision = registered.View, registered.View.Revision
	applied := *view.Setup.AppliedProvider
	producer := *applied.ProducerID
	// Restaging the same catalogue keeps the producer and changes nothing.
	same := must(f.store.StageProvider(revision, ModeExternal, &[]string{testCatalogue}[0]))
	if same.Revision != revision || *same.Setup.Provider.ProducerID != producer || !reflect.DeepEqual(*same.Setup.AppliedProvider, applied) {
		t.Fatal("restaging the same catalogue changed the producer or the document")
	}
	// Another catalogue is apply-pending; the applied registration stays.
	other := "/Users/example/other-catalogue"
	f.platform.dir(other, 901)
	pending := must(f.store.StageProvider(revision, ModeExternal, &other))
	if *pending.Setup.Provider.ProducerID == producer || !reflect.DeepEqual(*pending.Setup.AppliedProvider, applied) || f.store.ProviderState(*pending.Setup) != ProviderApplyPending {
		t.Fatal("staging another catalogue overwrote the applied registration or kept the producer")
	}
	if binding := f.store.Check(pending).Bindings[registered.Registered[0]]; binding.State != StateResolved {
		t.Fatal("staging another catalogue unresolved a still-matching applied binding", binding)
	}
	// Bundled needs the root; it is never confirmed by this unit.
	bundled := must(f.store.StageProvider(pending.Revision, ModeBundled, nil))
	if *bundled.Setup.Provider.RootID != bundled.Setup.Workspace.Root.RootID || *bundled.Setup.AppliedProvider.ProducerID != producer {
		t.Fatal("bundled staging did not name the root or touched the applied registration")
	}
	for _, test := range []struct {
		mode string
		dir  *string
		err  error
	}{
		{"remote", nil, ErrProviderInvalid},
		{ModeExternal, nil, ErrProviderInvalid},
		{ModeNone, &other, ErrProviderInvalid},
		{ModeExternal, &[]string{testState}[0], ErrCatalogueRefused},
	} {
		if _, err := f.store.StageProvider(bundled.Revision, test.mode, test.dir); !errors.Is(err, test.err) {
			t.Error(test.mode, err)
		}
	}
	empty := newFixture(t)
	if _, err := empty.store.StageProvider(0, ModeBundled, nil); !errors.Is(err, ErrRootRequired) {
		t.Fatal("bundled was staged without a root", err)
	}
}

func TestStartupConfirmsOnlyAMatchingStagedProvider(t *testing.T) {
	f := newFixture(t)
	view := must(f.store.StageProvider(0, ModeExternal, &[]string{testCatalogue}[0]))
	if view.Revision != 1 || view.Setup.AppliedProvider != nil || f.store.ProviderState(*view.Setup) != ProviderApplyPending {
		t.Fatal("staging the running catalogue confirmed it before startup")
	}
	f.store.config.Running = Running{Mode: ModeNone}
	if err := f.store.ConfirmApplied(); err != nil || f.store.View().Revision != 1 || f.store.View().Setup.AppliedProvider != nil {
		t.Fatal("a provider the dashboard does not run was confirmed", err)
	}
	// The next start runs the staged catalogue: it is confirmed under the lock.
	f.reopen()
	if err := f.store.ConfirmApplied(); err != nil {
		t.Fatal(err)
	}
	view = f.store.View()
	if view.Revision != 2 || view.Setup.AppliedProvider == nil || *view.Setup.AppliedProvider.ProducerID != *view.Setup.Provider.ProducerID {
		t.Fatal("startup did not confirm the matching staged provider")
	}
	// A start whose catalogue identity changed confirms nothing.
	f.platform.dir(testCatalogue, 999)
	f.reopen()
	if err := f.store.ConfirmApplied(); err != nil || f.store.View().Revision != 2 {
		t.Fatal("a changed identity was confirmed")
	}
	// No staged provider, no write: existing installations are not rewritten.
	g := newFixture(t)
	if err := g.store.ConfirmApplied(); err != nil || g.file.replaced != 0 {
		t.Fatal("startup wrote without a staged provider")
	}
}

func TestCheckoutRegistrationBindsExactRecordsAndTwoCheckouts(t *testing.T) {
	f := newFixture(t)
	root := f.platform.dir(testRoot, 100)
	root.children = []Child{f.platform.child(testRoot, "site-a", 201), f.platform.child(testRoot, "site-b", 202), f.platform.child(testRoot, "loose", 203), f.platform.child(testRoot, "twin", 204)}
	f.setRecords(record("project:site@site-a", "site", testRoot+"/site-a", "customers"), record("project:site@site-b", "site", testRoot+"/site-b", "personal"),
		record("project:twin-1", "twin", testRoot+"/twin", ""), record("project:twin-2", "twin", testRoot+"/twin", ""))
	revision := f.connected(t)
	rootID := f.store.View().Setup.Workspace.Root.RootID
	a, b, loose, twin := f.candidateFor(t, "site-a"), f.candidateFor(t, "site-b"), f.candidateFor(t, "loose"), f.candidateFor(t, "twin")
	result, err := f.store.RegisterCheckouts(revision, rootID, []string{a, b, loose, twin, "cd_AAAAAAAAAAAAAAAAAAAAAA"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Registered) != 2 || result.View.Revision != revision+1 {
		t.Fatal("two checkouts of one project did not get two bindings in one write", result.Registered)
	}
	want := map[string]string{loose: SkipRecordAbsent, twin: SkipRecordAmbiguous, "cd_AAAAAAAAAAAAAAAAAAAAAA": SkipCandidateUnknown}
	if len(result.Skipped) != 3 {
		t.Fatal(result.Skipped)
	}
	for _, skip := range result.Skipped {
		if want[skip.ID] != skip.Reason {
			t.Fatal("unexpected skip", skip)
		}
	}
	again, err := f.store.RegisterCheckouts(result.View.Revision, rootID, []string{a})
	if err != nil || len(again.Skipped) != 1 || again.Skipped[0].Reason != SkipAlreadyBound || again.View.Revision != result.View.Revision {
		t.Fatal("a bound record was bound again", again.Skipped, err)
	}
	check := f.store.Check(f.store.View())
	for _, id := range result.Registered {
		if check.Bindings[id].State != StateResolved {
			t.Fatal("a fresh binding is not resolved", check.Bindings[id])
		}
	}
	// A candidate whose directory changed since it was listed is not bound.
	f.setRecords(append(f.records.Rows, record("project:loose", "loose", testRoot+"/loose", ""))...)
	f.platform.dir(testRoot+"/loose", 299)
	drift, err := f.store.RegisterCheckouts(result.View.Revision, rootID, []string{loose})
	if err != nil || len(drift.Registered) != 0 || drift.Skipped[0].Reason != SkipCandidateUnknown {
		t.Fatal("a candidate was bound to a replaced directory", drift.Skipped, err)
	}
	// A changed root refuses the whole registration.
	f.platform.dir(testRoot, 150)
	if _, err := f.store.RegisterCheckouts(result.View.Revision, rootID, []string{loose}); !errors.Is(err, ErrRootChanged) {
		t.Fatal("a registration ran under a replaced root", err)
	}
}

func TestBindingStatesFollowRecordsAndDirectoryIncarnation(t *testing.T) {
	f := newFixture(t)
	root := f.platform.dir(testRoot, 100)
	root.children = []Child{f.platform.child(testRoot, "a", 201), f.platform.child(testRoot, "b", 202), f.platform.child(testRoot, "c", 203), f.platform.child(testRoot, "d", 204)}
	f.setRecords(record("project:a", "a", testRoot+"/a", ""), record("project:b", "b", testRoot+"/b", ""), record("project:c", "c", testRoot+"/c", ""), record("project:d", "d", testRoot+"/d", ""))
	revision := f.connected(t)
	rootID := f.store.View().Setup.Workspace.Root.RootID
	result := must(f.store.RegisterCheckouts(revision, rootID, []string{f.candidateFor(t, "a"), f.candidateFor(t, "b"), f.candidateFor(t, "c"), f.candidateFor(t, "d")}))
	ids := result.Registered
	// a: same path, new directory. b: path gone. c: record gone. d: declared ID changed.
	f.platform.dir(testRoot+"/a", 301)
	delete(f.platform.dirs, testRoot+"/b")
	f.setRecords(record("project:a", "a", testRoot+"/a", ""), record("project:b", "b", testRoot+"/b", ""), record("project:d", "d2", testRoot+"/d", ""))
	view := must(f.store.Retire(result.View.Revision, ids[3]))
	check := f.store.Check(view)
	for i, want := range []string{ReasonIdentityChanged, ReasonPathMissing, ReasonRecordAbsent} {
		if state := check.Bindings[ids[i]]; state.State != StateUnresolved || *state.Reason != want {
			t.Fatal("binding", i, state.State, *state.Reason)
		}
	}
	if check.Bindings[ids[3]].State != StateRetired {
		t.Fatal("a retired binding is not retired")
	}
	// Running another catalogue than the applied one replaces the producer.
	f.store.config.Running.CatalogueDirectory = "/Users/example/other-catalogue"
	f.records.Version += "x"
	if state := f.store.Check(view).Bindings[ids[0]]; *state.Reason != ReasonProducerReplaced {
		t.Fatal("bindings of another provider were checked against this catalogue", *state.Reason)
	}
	// The deadline leaves bindings unchecked, never resolved.
	f.store.config.Running.CatalogueDirectory = testCatalogue
	f.records.Version += "y"
	f.platform.inspect = func(string) { f.now = f.now.Add(time.Second) }
	for _, state := range f.store.Check(view).Bindings {
		if state.State == StateResolved {
			t.Fatal("a binding beyond the deadline is resolved")
		}
	}
}

func TestReassociationPreservesTheBindingAndRetireForgetRules(t *testing.T) {
	f := newFixture(t)
	root := f.platform.dir(testRoot, 100)
	root.children = []Child{f.platform.child(testRoot, "old", 201), f.platform.child(testRoot, "new", 202), f.platform.child(testRoot, "taken", 203)}
	f.setRecords(record("project:old", "site", testRoot+"/old", ""), record("project:taken", "taken", testRoot+"/taken", ""))
	revision := f.connected(t)
	rootID := f.store.View().Setup.Workspace.Root.RootID
	result := must(f.store.RegisterCheckouts(revision, rootID, []string{f.candidateFor(t, "old"), f.candidateFor(t, "taken")}))
	id := result.Registered[0]
	f.setRecords(record("project:site", "site", testRoot+"/new", ""), record("project:taken", "taken", testRoot+"/taken", ""))
	if _, _, err := f.store.Reassociate(result.View.Revision, id, rootID, f.candidateFor(t, "taken")); !errors.Is(err, ErrAlreadyBound) {
		t.Fatal("a binding moved onto another binding's record", err)
	}
	view, previous, err := f.store.Reassociate(result.View.Revision, id, rootID, f.candidateFor(t, "new"))
	if err != nil {
		t.Fatal(err)
	}
	moved := view.Setup.Bindings[0]
	if moved.BindingID != id || moved.Path != testRoot+"/new" || moved.RecordKey != "project:site" || moved.Evidence.Inode != 202 || previous.Path != testRoot+"/old" || previous.RecordKey != "project:old" {
		t.Fatal("reassociation did not keep the ID and replace the identity", moved, previous)
	}
	if _, err := f.store.Forget(view.Revision, id, nil); !errors.Is(err, ErrBindingNotRetired) {
		t.Fatal("an active binding was forgotten", err)
	}
	view = must(f.store.Retire(view.Revision, id))
	if _, _, err := f.store.Reassociate(view.Revision, id, rootID, f.candidateFor(t, "new")); !errors.Is(err, ErrBindingRetired) {
		t.Fatal("a retired binding was reassociated", err)
	}
	if _, err := f.store.Forget(view.Revision, id, func(string) bool { return true }); !errors.Is(err, ErrBindingReferenced) {
		t.Fatal("a referenced binding was forgotten", err)
	}
	if _, err := f.store.Forget(view.Revision, "bd_AAAAAAAAAAAAAAAAAAAAAA", nil); !errors.Is(err, ErrBindingUnknown) {
		t.Fatal("an unknown binding was forgotten", err)
	}
	view = must(f.store.Forget(view.Revision, id, func(string) bool { return false }))
	if view.HasBinding(id) {
		t.Fatal("forget kept the binding")
	}
}

func TestRegisterRecordsStaysBelowTheRoot(t *testing.T) {
	f := newFixture(t)
	f.platform.dir(testRoot+"/inside", 201)
	f.platform.dir(testRoot+"/deep", 202)
	f.platform.dir(testRoot+"/deep/site", 203)
	f.platform.dir(testRoot+"/other", 204).proof.UID = 502
	f.platform.dir(testRoot+"/other/site", 205)
	f.platform.dir(testRoot+"/mounted", 206).proof.Device = 2
	f.platform.dir("/Users/example/elsewhere", 207)
	f.setRecords(record("project:inside", "inside", testRoot+"/inside", "internal"), record("project:deep", "deep", testRoot+"/deep/site", ""),
		record("project:foreign", "foreign", testRoot+"/other/site", ""), record("project:mounted", "m", testRoot+"/mounted", ""),
		record("project:elsewhere", "e", "/Users/example/elsewhere", ""), record("project:prefix", "p", testRoot+"x/site", ""))
	revision := f.connected(t)
	rootID := f.store.View().Setup.Workspace.Root.RootID
	result := must(f.store.RegisterRecords(revision, rootID, []string{"project:inside", "project:deep", "project:foreign", "project:mounted", "project:elsewhere", "project:prefix", "project:absent"}))
	if len(result.Registered) != 2 {
		t.Fatal("records below the root were not bound", result.Skipped)
	}
	want := map[string]string{"project:foreign": SkipOutsideRoot, "project:mounted": SkipOutsideRoot, "project:elsewhere": SkipOutsideRoot, "project:prefix": SkipOutsideRoot, "project:absent": SkipRecordAbsent}
	for _, skip := range result.Skipped {
		if want[skip.ID] != skip.Reason {
			t.Fatal("unexpected skip", skip)
		}
	}
	if len(result.Skipped) != len(want) {
		t.Fatal(result.Skipped)
	}
}

func TestBindingLimitRefusesTheWholeRegistration(t *testing.T) {
	f := newFixture(t)
	f.platform.dir(testRoot+"/last", 201)
	f.setRecords(record("project:last", "last", testRoot+"/last", ""))
	revision := f.connected(t)
	view := f.store.View()
	setup := view.Setup.clone()
	for i := range MaxBindings {
		id := must(NewID(PrefixBinding))
		setup.Bindings = append(setup.Bindings, Binding{BindingID: id, ProducerID: *setup.AppliedProvider.ProducerID, RecordKey: "project:filler-" + string(rune('a'+i%26)) + id, Path: testRoot + "/x", Evidence: Evidence{Birth: birthText(testBirth)}, RegisteredAt: f.store.now()})
	}
	data, _ := encodeDocument(testHost, revision, setup)
	if len(data) > state.SetupSizeLimit {
		t.Fatal("the largest binding registry does not fit the document limit", len(data))
	}
	f.file.data = data
	f.reopen()
	if _, err := f.store.RegisterRecords(revision, setup.Workspace.Root.RootID, []string{"project:last"}); !errors.Is(err, ErrBindingLimit) {
		t.Fatal("a binding beyond the limit was taken", err)
	}
}

func TestDirectoryListingIsBoundedPaginatedAndExplicit(t *testing.T) {
	f := newFixture(t)
	root := f.platform.dir(testRoot, 100)
	children := []Child{{Name: "link", Kind: ChildLink, UID: 501, Device: 1}, {Name: "file", Kind: ChildOther, UID: 501, Device: 1},
		{Name: "foreign", Kind: ChildDirectory, UID: 502, Device: 1}, {Name: "mount", Kind: ChildDirectory, UID: 501, Device: 2},
		{Name: "denied", Kind: ChildDirectory, UID: 501, Device: 1, Unreadable: true}, {Name: "bad\xffname", Kind: ChildDirectory, UID: 501, Device: 1, Birth: testBirth}}
	for i := range DirectoryEntries {
		children = append(children, Child{Name: "p" + string(rune('A'+i/676)) + string(rune('a'+i/26%26)) + string(rune('a'+i%26)), Kind: ChildDirectory, UID: 501, Device: 1, Inode: uint64(1000 + i), Birth: testBirth, Git: i == 0})
	}
	root.children = children
	view := must(f.store.RegisterRoot(0, testRoot, testRoot, nil))
	rootID := view.Setup.Workspace.Root.RootID
	page := must(f.store.List(rootID, nil, nil))
	// The platform read at most 4,096 names; the six special ones sort first
	// or are omitted.
	if !page.Truncated || len(page.Entries) != PageEntries || page.NextCursor == nil || !page.Incomplete {
		t.Fatal("the first page is not bounded and explicit", len(page.Entries), page.Truncated, page.Incomplete)
	}
	for _, reason := range []string{OmitSymlink, OmitNotDirectory, OmitNotOwned, OmitMountPoint, OmitUnreadable} {
		if page.Omitted[reason] != 1 {
			t.Fatal("omission not counted", reason, page.Omitted)
		}
	}
	if page.Entries[0].Display != `bad\xFFname` {
		t.Fatal("an invalid name was not escaped", page.Entries[0].Display)
	}
	total := len(page.Entries)
	for page.NextCursor != nil {
		page = must(f.store.List(rootID, nil, page.NextCursor))
		total += len(page.Entries)
	}
	if total != DirectoryEntries-5 {
		t.Fatal("the pages do not cover the listing once", total)
	}
	if _, err := f.store.List(rootID, nil, &[]string{"cu_unknown"}[0]); !errors.Is(err, ErrCursorUnknown) {
		t.Fatal("an unknown cursor was taken", err)
	}
	if _, err := f.store.List("rt_AAAAAAAAAAAAAAAAAAAAAA", nil, nil); !errors.Is(err, ErrRootUnknown) {
		t.Fatal("an unknown root was listed", err)
	}
	// Candidate IDs expire after ten minutes and are bound to their root.
	first := must(f.store.List(rootID, nil, nil)).Entries[1].CandidateID
	f.now = f.now.Add(CandidateLifetime)
	if f.store.candidates.lookup(first, rootID, f.now) != nil {
		t.Fatal("an expired candidate was still valid")
	}
	f.platform.dir(testRoot, 101)
	if _, err := f.store.List(rootID, nil, nil); !errors.Is(err, ErrRootChanged) {
		t.Fatal("a replaced root was listed", err)
	}
}

func TestResolveChecksEveryComponent(t *testing.T) {
	f := newFixture(t)
	f.platform.dir(testRoot+"/a", 201)
	f.platform.dir(testRoot+"/a/b", 202).projectYML = true
	f.platform.dirs[testRoot+"/link"] = &fakeDir{err: ErrSymlink}
	f.platform.dir(testRoot+"/foreign", 203).proof.UID = 502
	f.platform.dir(testRoot+"/foreign/x", 204)
	view := must(f.store.RegisterRoot(0, testRoot, testRoot, nil))
	rootID := view.Setup.Workspace.Root.RootID
	entry := must(f.store.Resolve(rootID, "a/b"))
	if entry.Display != "b" || len(entry.Markers) != 1 || entry.Markers[0] != "project-yml" || !ValidID(PrefixCandidate, entry.CandidateID) {
		t.Fatal("an exact entry was not resolved", entry)
	}
	for _, test := range []struct{ relative, reason string }{{"link", OmitSymlink}, {"foreign/x", OmitNotOwned}, {"a/missing", RefuseMissing}} {
		if _, err := f.store.Resolve(rootID, test.relative); !errors.Is(err, ErrCandidateRefused) || refusalReason(err) != test.reason {
			t.Error(test.relative, err, refusalReason(err))
		}
	}
	for _, bad := range []string{"", "/a", "a//b", "a/./b", "a/../b", strings.Repeat("a/", 16) + "a"} {
		if _, err := f.store.Resolve(rootID, bad); !errors.Is(err, ErrPathInvalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestDocumentRoundTripIsStrict(t *testing.T) {
	f := newFixture(t)
	f.platform.dir(testRoot+"/a", 201)
	f.setRecords(record("project:a", "", testRoot+"/a", ""))
	revision := f.connected(t)
	must(f.store.RegisterRecords(revision, f.store.View().Setup.Workspace.Root.RootID, []string{"project:a"}))
	parsed, problem := parseDocument(f.file.data, testHost)
	if problem != "" || len(parsed.Setup.Bindings) != 1 || parsed.Setup.Bindings[0].ProjectID != nil {
		t.Fatal("a written document does not read back", problem)
	}
	var raw map[string]any
	if json.Unmarshal(f.file.data, &raw) != nil || raw["hostId"] != testHost {
		t.Fatal("the wrapper is not the contract's")
	}
	if strings.Contains(string(f.file.data), `<`) {
		t.Fatal("markup was escaped")
	}
}

func TestMainFolderSelectionStaysBoundAndMigrates(t *testing.T) {
	f := newFixture(t)
	root := f.platform.dir(testRoot, 100)
	root.children = []Child{f.platform.child(testRoot, "one", 201), f.platform.child(testRoot, "two", 202)}
	f.setRecords(record("site@one", "site", testRoot+"/one", ""), record("site@two", "site", testRoot+"/two", ""))
	revision := f.connected(t)
	registered := must(f.store.RegisterRecords(revision, f.store.View().Setup.Workspace.Root.RootID, []string{"site@one", "site@two"}))
	ids := registered.Registered
	view := must(f.store.SelectMain(registered.View.Revision, ids[1]))
	if view.Setup.Bindings[0].Main || !view.Setup.Bindings[1].Main {
		t.Fatal("registration order became main")
	}
	if !strings.Contains(string(f.file.data), `"version":2`) {
		t.Fatal("explicit intent needs version 2")
	}
	f.reopen()
	view = f.store.View()
	if !view.Setup.Bindings[1].Main {
		t.Fatal("choice was not durable")
	}
	f.platform.dir(testRoot+"/two", 999)
	if f.store.Check(view).Bindings[ids[1]].State != StateUnresolved || !view.Setup.Bindings[1].Main || view.Setup.Bindings[0].Main {
		t.Fatal("unresolved selection promoted a replacement")
	}
	if _, err := f.store.SelectMain(view.Revision, ids[1]); !errors.Is(err, ErrRecordAbsent) {
		t.Fatal("unresolved binding accepted", err)
	}
	if _, err := f.store.SelectMain(view.Revision-1, ids[0]); !errors.Is(err, ErrConflict) {
		t.Fatal("stale revision accepted", err)
	}
	view = must(f.store.SelectMain(view.Revision, ids[0]))
	if !view.Setup.Bindings[0].Main || view.Setup.Bindings[1].Main {
		t.Fatal("explicit replacement failed")
	}
	view = must(f.store.Retire(view.Revision, ids[0]))
	forgot := must(f.store.Forget(view.Revision, ids[0], nil))
	if forgot.HasBinding(ids[0]) {
		t.Fatal("explicit forget retained retired main")
	}
	// Version 1 has no primary intent, including a unique registered binding.
	var document map[string]any
	if json.Unmarshal(f.file.data, &document) != nil {
		t.Fatal("document")
	}
	document["version"] = float64(1)
	for _, b := range document["setup"].(map[string]any)["bindings"].([]any) {
		delete(b.(map[string]any), "main")
	}
	f.file.data = []byte(mustJSONSetup(document))
	f.reopen()
	view = f.store.View()
	if !view.Available || view.Setup.Bindings[0].Main {
		t.Fatal("legacy registration inferred main")
	}
	title := "Migrated"
	must(f.store.SaveWorkspace(view.Revision, &title))
	if !strings.Contains(string(f.file.data), `"version":1`) || strings.Contains(string(f.file.data), `"main"`) {
		t.Fatal("ordinary write broke legacy rollback compatibility")
	}
}
func mustJSONSetup(value any) string { b, _ := json.Marshal(value); return string(b) }

func TestMainFolderExplicitReassociation(t *testing.T) {
	for _, nextID := range []string{"site", "different"} {
		f := newFixture(t)
		root := f.platform.dir(testRoot, 100)
		root.children = []Child{f.platform.child(testRoot, "old", 201), f.platform.child(testRoot, "new", 202)}
		f.setRecords(record("old", "site", testRoot+"/old", ""))
		revision := f.connected(t)
		rootID := f.store.View().Setup.Workspace.Root.RootID
		registered := must(f.store.RegisterRecords(revision, rootID, []string{"old"}))
		id := registered.Registered[0]
		view := must(f.store.SelectMain(registered.View.Revision, id))
		f.setRecords(record("new", nextID, testRoot+"/new", ""))
		view, _, err := f.store.Reassociate(view.Revision, id, rootID, f.candidateFor(t, "new"))
		if err != nil {
			t.Fatal(err)
		}
		if view.Setup.Bindings[0].Main != (nextID == "site") || view.Setup.Bindings[0].Path != testRoot+"/new" {
			t.Fatal("main choice not scoped to same project on explicit move")
		}
	}
}

func TestListingCandidatePathLimits(t *testing.T) {
	f := newFixture(t)
	view := must(f.store.RegisterRoot(0, testRoot, testRoot, nil))
	rootID := view.Setup.Workspace.Root.RootID
	for _, tc := range []struct {
		parent, accepted, rejected string
	}{
		{strings.Repeat("a/", 14) + "a", "last", ""},
		{strings.Repeat("b/", 15) + "b", "", "too-deep"},
		{strings.Repeat(strings.Repeat("c", 255)+"/", 4) + "c", "", ""},
		{strings.Repeat(strings.Repeat("d", 255)+"/", 3) + strings.Repeat("d", 253), "ok", "long"},
	} {
		if tc.accepted == "" && tc.rejected == "" {
			if _, err := f.store.Resolve(rootID, tc.parent); !errors.Is(err, ErrPathInvalid) {
				t.Fatal("overlong parent accepted", err)
			}
			continue
		}
		p := testRoot
		seed := uint64(1000)
		for _, name := range strings.Split(tc.parent, "/") {
			p += "/" + name
			f.platform.dir(p, seed)
			seed++
		}
		for _, name := range []string{tc.accepted, tc.rejected} {
			if name != "" {
				dir := f.platform.dirs[p]
				dir.children = append(dir.children, f.platform.child(p, name, seed))
				seed++
			}
		}
		parent := must(f.store.Resolve(rootID, tc.parent))
		list := must(f.store.List(rootID, &parent.CandidateID, nil))
		wantEntries := 0
		if tc.accepted != "" {
			wantEntries = 1
		}
		if list.Truncated != (tc.rejected != "") || len(list.Entries) != wantEntries {
			t.Fatalf("unexpected bounded listing %+v", list)
		}
		if tc.accepted != "" && list.Entries[0].Display != tc.accepted {
			t.Fatalf("unexpected candidate %+v", list.Entries)
		}
	}
}

func TestCheckDoesNotExposeCachedBindingState(t *testing.T) {
	f := newFixture(t)
	binding := Binding{BindingID: "synthetic"}
	view := View{Setup: &Setup{Bindings: []Binding{binding}}}
	result := f.store.Check(view)
	state := result.Bindings[binding.BindingID]
	*state.Reason = "caller mutation"
	delete(result.Bindings, binding.BindingID)
	cached := f.store.checker.last.Bindings[binding.BindingID]
	if cached.Reason == nil || *cached.Reason != ReasonProducerReplaced {
		t.Fatalf("caller modified cached binding: %+v", cached)
	}
}

func TestSelectMainChecksOnlyItsTarget(t *testing.T) {
	f := newFixture(t)
	first, second := testRoot+"/first", testRoot+"/second"
	f.platform.dir(first, 201)
	f.platform.dir(second, 202)
	f.setRecords(record("project:first", "site", first, ""), record("project:second", "site", second, ""))
	revision := f.connected(t)
	rootID := f.store.View().Setup.Workspace.Root.RootID
	result := must(f.store.RegisterRecords(revision, rootID, []string{"project:first", "project:second"}))
	f.platform.inspect = func(path string) {
		if path == first || path == testRoot {
			t.Fatalf("SelectMain inspected unrelated directory %q", path)
		}
	}
	got := must(f.store.SelectMain(result.View.Revision, result.Registered[1]))
	if got.Setup.Bindings[0].Main || !got.Setup.Bindings[1].Main {
		t.Fatal("target selection was not saved")
	}
}

func TestRegistrationIndexesSeeBindingsAddedInTheSameCall(t *testing.T) {
	for _, via := range []string{"record", "candidate"} {
		t.Run(via, func(t *testing.T) {
			f := newFixture(t)
			path := testRoot + "/site"
			f.platform.dir(path, 201)
			key := "project:site"
			f.setRecords(record(key, "site", path, ""))
			revision := f.connected(t)
			rootID := f.store.View().Setup.Workspace.Root.RootID
			var result Registration
			if via == "record" {
				result = must(f.store.RegisterRecords(revision, rootID, []string{key, key}))
			} else {
				id := must(f.store.Resolve(rootID, "site")).CandidateID
				result = must(f.store.RegisterCheckouts(revision, rootID, []string{id, id}))
			}
			if len(result.Registered) != 1 || len(result.Skipped) != 1 || result.Skipped[0].Reason != SkipAlreadyBound {
				t.Fatalf("duplicate registration result %+v", result)
			}
		})
	}
}

func TestSuggestedRoots(t *testing.T) {
	f := newFixture(t)
	home := f.platform.home
	f.platform.dir(home+"/Projects", 101)
	f.platform.dir(home+"/projects", 101) // Case-insensitive volume.
	f.platform.dir(home+"/code", 102).proof.Perm = 0777
	f.platform.dir(home+"/src", 103).err = ErrSymlink
	f.platform.dir(home+"/unlisted", 104)
	got := f.store.SuggestedRoots(Workspace{})
	if !reflect.DeepEqual(got, []string{testRoot, home + "/Projects"}) {
		t.Fatalf("suggestions = %v", got)
	}
	for _, registered := range []string{testRoot, testRoot + "/nested"} {
		got = f.store.SuggestedRoots(Workspace{Root: &Root{Path: registered}})
		if !reflect.DeepEqual(got, []string{home + "/Projects"}) {
			t.Fatalf("suggestions with %s registered = %v", registered, got)
		}
	}
	maxed := make([]Root, MaxRoots)
	for i := range maxed {
		maxed[i] = Root{Path: fmt.Sprintf("%s/extra-%d", home, i)}
	}
	if got := f.store.SuggestedRoots(Workspace{Roots: maxed}); len(got) != 0 {
		t.Fatalf("expected no suggestions at MaxRoots, got %v", got)
	}
	f.platform.home = ""
	if got := f.store.SuggestedRoots(Workspace{}); len(got) != 0 || f.file.exists {
		t.Fatal("expected no suggestions or persisted changes without a home")
	}
}

func TestSuggestedRootsAreCapped(t *testing.T) {
	f := newFixture(t)
	for i, name := range suggestedNames {
		f.platform.dir(f.platform.home+"/"+name, uint64(300+i))
	}
	if got := f.store.SuggestedRoots(Workspace{}); len(got) != MaxSuggestions {
		t.Fatalf("suggestions = %v", got)
	}
}

func TestSurveySuggestionCountsWithoutWriting(t *testing.T) {
	f := newFixture(t)
	root := f.platform.home + "/Projects"
	top := f.platform.dir(root, 400)
	add := func(parent *fakeDir, path, name string, inode uint64, git bool) *fakeDir {
		child := f.platform.child(path, name, inode)
		child.Git = git
		parent.children = append(parent.children, child)
		return f.platform.dirs[path+"/"+name]
	}
	site := add(top, root, "site", 401, true)
	add(site, root+"/site", "nested", 402, true) // Discovery stops at the outer checkout.
	group := add(top, root, "group", 403, false)
	add(group, root+"/group", "one", 404, true)
	add(group, root+"/group", "two", 405, true)
	modules := add(top, root, "node_modules", 406, false)
	add(modules, root+"/node_modules", "package", 407, true)
	top.children = append(top.children, Child{Name: "linked", Kind: ChildLink, UID: 501, Device: 1, Inode: 408, Birth: testBirth, Git: true})

	got, err := f.store.SurveySuggestion(t.Context(), root)
	if err != nil || got != (Survey{Path: root, Repositories: 3}) {
		t.Fatalf("survey = %+v, %v", got, err)
	}
	if f.file.exists {
		t.Fatal("a count saved settings")
	}

	// Folders below the depth limit leave the number a lower bound.
	parent, path := group, root+"/group"
	for i := range searchMaxDepth {
		parent = add(parent, path, "deep", uint64(410+i), false)
		path += "/deep"
	}
	if got, err = f.store.SurveySuggestion(t.Context(), root); err != nil || got.Repositories != 3 || !got.Partial {
		t.Fatalf("deep survey = %+v, %v", got, err)
	}

	// A suggestion that is itself a checkout is one project.
	top.git = true
	if got, err = f.store.SurveySuggestion(t.Context(), root); err != nil || got != (Survey{Path: root, Repositories: 1}) {
		t.Fatalf("checkout survey = %+v, %v", got, err)
	}

	for _, refused := range []string{"", "~/Projects", root + "/group", "/Users/example", "/Users/example/unlisted"} {
		if _, err := f.store.SurveySuggestion(t.Context(), refused); !errors.Is(err, ErrRootUnknown) {
			t.Fatalf("survey of %q: %v", refused, err)
		}
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.store.SurveySuggestion(cancelled, root); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("cancelled survey: %v", err)
	}
}

// surveyFixture suggests ~/Projects with one repository and one plain folder.
func surveyFixture(t *testing.T) (*fixture, string, *fakeDir) {
	f := newFixture(t)
	root := f.platform.home + "/Projects"
	top := f.platform.dir(root, 400)
	site := f.platform.child(root, "site", 401)
	site.Git = true
	top.children = []Child{site, f.platform.child(root, "group", 402)}
	return f, root, top
}

func TestSurveyCountsWhatCannotBeReadAsUnknown(t *testing.T) {
	for name, change := range map[string]func(f *fixture, root string, top *fakeDir){
		"unreadable child": func(f *fixture, root string, top *fakeDir) { top.children[1].Unreadable = true },
		"child without status": func(f *fixture, root string, top *fakeDir) {
			top.children[1] = Child{Name: "group", Kind: ChildOther, Unreadable: true}
		},
		"failed listing": func(f *fixture, root string, top *fakeDir) { f.platform.dirs[root+"/group"].err = ErrUnreadable },
		"another owner":  func(f *fixture, root string, top *fakeDir) { top.children[1].UID = 502 },
		"another volume": func(f *fixture, root string, top *fakeDir) { top.children[1].Device = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			f, root, top := surveyFixture(t)
			change(f, root, top)
			if got, err := f.store.SurveySuggestion(t.Context(), root); err != nil || got != (Survey{Path: root, Repositories: 1, Partial: true}) {
				t.Fatalf("survey = %+v, %v", got, err)
			}
		})
	}
	// A skipped folder, a file and a link hide no project that would be listed.
	f, root, top := surveyFixture(t)
	top.children = append(top.children, Child{Name: "node_modules", Kind: ChildDirectory, Unreadable: true, UID: 501, Device: 1}, Child{Name: "notes.txt", Kind: ChildOther, UID: 501, Device: 1}, Child{Name: "linked", Kind: ChildLink, UID: 501, Device: 1})
	if got, err := f.store.SurveySuggestion(t.Context(), root); err != nil || got.Partial {
		t.Fatalf("survey = %+v, %v", got, err)
	}
}

func TestSurveyRefusesAFolderThatChangedAfterItsCheck(t *testing.T) {
	for name, change := range map[string]func(*fakeDir){
		"identity": func(d *fakeDir) { d.proof.Inode++ },
		"owner":    func(d *fakeDir) { d.proof.UID++ },
		"mode":     func(d *fakeDir) { d.proof.Perm = 0o777 },
		"volume":   func(d *fakeDir) { d.proof.Local = false },
	} {
		t.Run(name, func(t *testing.T) {
			f, root, top := surveyFixture(t)
			f.platform.markers = func(string) { change(top) }
			if _, err := f.store.SurveySuggestion(t.Context(), root); !errors.Is(err, ErrRootChanged) {
				t.Fatalf("survey = %v", err)
			}
		})
	}
}

func TestSurveyDeadlineIsALowerBoundButAChangeIsNot(t *testing.T) {
	t.Run("deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f, root, _ := surveyFixture(t)
			f.platform.list = func(path string) {
				if path == root+"/group" {
					time.Sleep(surveyDeadline + time.Second)
				}
			}
			f.platform.child(root+"/group", "late", 403)
			f.platform.dirs[root+"/group"].children = []Child{{Name: "late", Kind: ChildDirectory, UID: 501, Device: 1, Inode: 403, Birth: testBirth, Git: true}}
			if got, err := f.store.SurveySuggestion(t.Context(), root); err != nil || got != (Survey{Path: root, Repositories: 1, Partial: true}) {
				t.Fatalf("survey = %+v, %v", got, err)
			}
		})
	})
	t.Run("change at the deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f, root, top := surveyFixture(t)
			f.platform.list = func(string) { time.Sleep(surveyDeadline + time.Second); top.proof.Inode++ }
			if got, err := f.store.SurveySuggestion(t.Context(), root); !errors.Is(err, ErrRootChanged) {
				t.Fatalf("survey = %+v, %v", got, err)
			}
		})
	})
}

func TestSurveysAreBounded(t *testing.T) {
	f, root, _ := surveyFixture(t)
	started, release := make(chan struct{}, maxSurveys), make(chan struct{})
	f.platform.list = func(path string) {
		if path == root {
			started <- struct{}{}
			<-release
		}
	}
	done := make(chan error, maxSurveys)
	for range maxSurveys {
		go func() { _, err := f.store.SurveySuggestion(t.Context(), root); done <- err }()
	}
	for range maxSurveys {
		<-started
	}
	if _, err := f.store.SurveySuggestion(t.Context(), root); !errors.Is(err, ErrSurveyBusy) {
		t.Fatalf("a count beyond the bound: %v", err)
	}
	close(release)
	for range maxSurveys {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	f.platform.list = nil
	if _, err := f.store.SurveySuggestion(t.Context(), root); err != nil {
		t.Fatalf("a finished count kept its place: %v", err)
	}
}
