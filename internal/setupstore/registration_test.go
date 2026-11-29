package setupstore

import (
	"errors"
	"github.com/jochenrieger/aid/internal/state"
	"path/filepath"
	"reflect"
	"testing"
)

// All state and directory proofs are synthetic and detached from host state.
func bundledFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	v := must(f.store.RegisterRoot(0, testRoot, testRoot, nil))
	v = must(f.store.StageProvider(v.Revision, ModeBundled, nil))
	id := *v.Setup.Provider.ProducerID
	dir := filepath.Join(testState, "catalogue-providers", id, "catalogue")
	f.platform.dir(dir, 901)
	cfg := f.config()
	cfg.Running = Running{Mode: ModeBundled, ProducerID: id, WorkspaceRoot: testRoot, CatalogueDirectory: dir}
	f.store = Open(f.file, cfg)
	return f
}
func frozen(f *fixture) AppliedProvider {
	v := f.store.View()
	r := v.Setup.Workspace.Root
	running := f.store.config.Running
	id, dir := running.ProducerID, running.CatalogueDirectory
	e := f.platform.dirs[dir].proof.Evidence()
	return AppliedProvider{Mode: ModeBundled, ProducerID: &id, CatalogueDirectory: &dir, CatalogueEvidence: &e, RootID: &r.RootID, WorkspaceRoot: &r.Path, RootEvidence: &r.Evidence, AppliedAt: f.now.Format("2006-01-02T15:04:05.999999999Z07:00")}
}
func TestFrozenBundledConfirmationPreservesPendingValuesAndIsIdempotent(t *testing.T) {
	f := bundledFixture(t)
	a := frozen(f)
	if err := f.store.ConfirmApplied(); !errors.Is(err, ErrUnavailable) {
		t.Fatal("mutable confirmation accepted bundled", err)
	}
	if _, err := f.store.BundledRegistration(); err == nil {
		t.Fatal("argv became proof")
	}
	// Desired B arrives before frozen A is confirmed.
	next := testRoot + "-next"
	f.platform.dir(next, 1234)
	id := f.store.View().Setup.Workspace.Root.RootID
	must(f.store.RegisterRoot(f.store.View().Revision, next, next, &id))
	before := f.store.View()
	if err := f.store.ConfirmFrozen(a); err != nil {
		t.Fatal(err)
	}
	got := f.store.View()
	if !reflect.DeepEqual(before.Setup.Provider, got.Setup.Provider) || !reflect.DeepEqual(before.Setup.Workspace, got.Setup.Workspace) || got.Revision != before.Revision+1 {
		t.Fatal("confirmation changed desired fields")
	}
	if _, err := f.store.BundledRegistration(); err != nil {
		t.Fatal(err)
	}
	writes := f.file.replaced
	a.AppliedAt = f.now.Add(1000).Format("2006-01-02T15:04:05.999999999Z07:00")
	if err := f.store.ConfirmFrozen(a); err != nil || f.file.replaced != writes {
		t.Fatal("idempotence", err)
	}
	// The caller's pointers cannot mutate the applied record after acceptance.
	*a.ProducerID = "invalid"
	if !ValidID(PrefixProducer, *f.store.View().Setup.AppliedProvider.ProducerID) {
		t.Fatal("retained caller pointer")
	}
}
func TestFrozenSelectionBOverridesValidAAndRollbackAWhileDesiredB(t *testing.T) {
	f := bundledFixture(t)
	a := frozen(f)
	if err := f.store.ConfirmFrozen(a); err != nil {
		t.Fatal(err)
	}
	next := testRoot + "-next"
	f.platform.dir(next, 1234)
	old := f.store.View().Setup.Workspace.Root.RootID
	v := must(f.store.RegisterRoot(f.store.View().Revision, next, next, &old))
	bID := *v.Setup.Provider.ProducerID
	bDir := filepath.Join(testState, "catalogue-providers", bID, "catalogue")
	f.platform.dir(bDir, 902)
	f.store.config.Running = Running{Mode: ModeBundled, ProducerID: bID, WorkspaceRoot: next, CatalogueDirectory: bDir}
	b := frozen(f)
	if err := f.store.ConfirmFrozen(b); err != nil {
		t.Fatal(err)
	}
	if *f.store.View().Setup.AppliedProvider.ProducerID != bID {
		t.Fatal("old A overrode explicit B")
	}
	f.store.config.Running = Running{Mode: ModeBundled, ProducerID: *a.ProducerID, WorkspaceRoot: *a.WorkspaceRoot, CatalogueDirectory: *a.CatalogueDirectory}
	if err := f.store.ConfirmFrozen(a); err != nil {
		t.Fatal(err)
	}
	got := f.store.View().Setup
	if *got.AppliedProvider.ProducerID != *a.ProducerID || *got.Provider.ProducerID != bID {
		t.Fatal("rollback consulted desired")
	}
}
func TestBundledRegistrationRefusesCurrentDrift(t *testing.T) {
	for _, kind := range []string{"root-inode", "root-birth", "root-device", "catalogue-inode", "catalogue-birth", "catalogue-device", "root-mode", "catalogue-mode", "catalogue-owner", "producer", "path", "root-path", "missing-child", "foreign-host", "malformed-producer"} {
		t.Run(kind, func(t *testing.T) {
			f := bundledFixture(t)
			a := frozen(f)
			if err := f.store.ConfirmFrozen(a); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "root-inode":
				f.platform.dirs[testRoot].proof.Inode++
			case "root-birth":
				f.platform.dirs[testRoot].proof.Birth = f.now
			case "root-device":
				f.platform.dirs[testRoot].proof.Device++
			case "catalogue-birth":
				f.platform.dirs[*a.CatalogueDirectory].proof.Birth = f.now
			case "catalogue-device":
				f.platform.dirs[*a.CatalogueDirectory].proof.Device++
			case "catalogue-mode":
				f.platform.dirs[*a.CatalogueDirectory].proof.Perm = 0777
			case "root-path":
				f.store.config.Running.WorkspaceRoot = testRoot + "-different"
			case "missing-child":
				delete(f.platform.dirs, *a.CatalogueDirectory)
			case "foreign-host":
				cfg := f.store.config
				cfg.HostID = "foreign-host"
				f.store = Open(f.file, cfg)
			case "malformed-producer":
				setup := f.store.View().Setup
				setup.AppliedProvider.ProducerID = stringPointer("invalid")
				f.file.data, _ = encodeDocument(testHost, f.store.View().Revision, *setup)
				f.store = Open(f.file, f.store.config)
			case "catalogue-inode":
				f.platform.dirs[*a.CatalogueDirectory].proof.Inode++
			case "root-mode":
				f.platform.dirs[testRoot].proof.Perm = 0777
			case "catalogue-owner":
				f.platform.dirs[*a.CatalogueDirectory].proof.UID++
			case "producer":
				f.store.config.Running.ProducerID = "pr_AAAAAAAAAAAAAAAAAAAAAA"
			case "path":
				f.store.config.Running.CatalogueDirectory = testCatalogue
			}
			writes := f.file.replaced
			if _, err := f.store.BundledRegistration(); err == nil || f.file.replaced != writes {
				t.Fatal("drift accepted or wrote")
			}
		})
	}
}
func TestFrozenConfirmationFailedOrUncertainNeverAuthorizesWorker(t *testing.T) {
	for _, failure := range []error{errors.New("failed"), state.ErrNamesUncertain} {
		f := bundledFixture(t)
		a := frozen(f)
		f.file.fail = failure
		if err := f.store.ConfirmFrozen(a); err == nil {
			t.Fatal("write failure hidden")
		}
		if _, err := f.store.BundledRegistration(); err == nil {
			t.Fatal("failed confirmation authorized worker")
		}
	}
}
func TestFrozenNoneUsesSourceFreeArgvAndPreservesDesired(t *testing.T) {
	f := bundledFixture(t)
	before := f.store.View()
	f.store.config.Running = Running{Mode: ModeNone}
	if err := f.store.ConfirmFrozen(AppliedProvider{Mode: ModeNone, AppliedAt: f.now.Format("2006-01-02T15:04:05Z07:00")}); err != nil {
		t.Fatal(err)
	}
	v := f.store.View()
	if v.Setup.AppliedProvider.ProducerID != nil || v.Setup.AppliedProvider.Mode != ModeNone || !reflect.DeepEqual(before.Setup.Provider, v.Setup.Provider) {
		t.Fatal("none used desired producer")
	}
}
func TestFrozenWrongTopologyAndLegacyExternalCannotClaimSelection(t *testing.T) {
	f := bundledFixture(t)
	a := frozen(f)
	f.store.config.Running.ProducerID = "pr_AAAAAAAAAAAAAAAAAAAAAA"
	if err := f.store.ConfirmFrozen(a); err == nil {
		t.Fatal("different selector accepted")
	}
	f.store.config.Running = Running{Mode: ModeExternal, CatalogueDirectory: testCatalogue}
	producer := "pr_AAAAAAAAAAAAAAAAAAAAAA"
	e := f.platform.dirs[testCatalogue].proof.Evidence()
	dir := testCatalogue
	if err := f.store.ConfirmFrozen(AppliedProvider{Mode: ModeExternal, ProducerID: &producer, CatalogueDirectory: &dir, CatalogueEvidence: &e, AppliedAt: a.AppliedAt}); err == nil {
		t.Fatal("legacy claimed frozen registration")
	}
}

func TestExternalExplicitReregistrationStillConfirmsNewIncarnation(t *testing.T) {
	f := newFixture(t)
	f.connected(t)
	old := *f.store.View().Setup.AppliedProvider.ProducerID
	f.platform.dir(testCatalogue, 9999)
	v := must(f.store.StageProvider(f.store.View().Revision, ModeExternal, stringPointer(testCatalogue)))
	if *v.Setup.Provider.ProducerID == old {
		t.Fatal("replacement reused producer")
	}
	if err := f.store.ConfirmApplied(); err != nil {
		t.Fatal(err)
	}
	applied := f.store.View().Setup.AppliedProvider
	if *applied.ProducerID == old || !f.store.appliedMatches(applied) {
		t.Fatal("explicit external replacement did not confirm")
	}
}
func TestBindingCoalescingIncludesRecordAvailabilityWithUnchangedVersion(t *testing.T) {
	f := newFixture(t)
	f.platform.dir(testRoot+"/project", 204)
	f.setRecords(record("project:synthetic", "synthetic", testRoot+"/project", "personal"))
	revision := f.connected(t)
	v := f.store.View()
	result := must(f.store.RegisterRecords(revision, v.Setup.Workspace.Root.RootID, []string{"project:synthetic"}))
	binding := result.Registered[0]
	v = f.store.View()
	if got := f.store.Check(v).Bindings[binding]; got.State != StateResolved {
		t.Fatal("initial binding not resolved")
	}
	// Model a completed check whose coalescing window includes the next reader:
	// it must never supply a resolved result to a different availability state,
	// even if another Records adapter retains the same projection version.
	f.store.checker.lastStart = f.store.checker.arrivals.Load() + 1
	version := f.records.Version
	f.records.Available = false
	if got := f.store.Check(v).Bindings[binding]; got.State != StateUnresolved {
		t.Fatal("availability change reused a resolved coalesced result", got)
	}
	if f.records.Version != version {
		t.Fatal("test changed payload version")
	}
	// An ordinary nonterminal source outage may recover when its registration
	// remains valid. Availability must invalidate coalescing in both directions.
	f.store.checker.lastStart = f.store.checker.arrivals.Load() + 1
	f.records.Available = true
	if got := f.store.Check(v).Bindings[binding]; got.State != StateResolved {
		t.Fatal("valid availability recovery reused an unresolved result", got)
	}
}

func stringPointer(s string) *string { return &s }

func TestStrictBundledDocumentRefusesOldFixedPathAndDesiredChildEvidence(t *testing.T) {
	for _, kind := range []string{"old-path", "desired-evidence"} {
		t.Run(kind, func(t *testing.T) {
			f := bundledFixture(t)
			a := frozen(f)
			if err := f.store.ConfirmFrozen(a); err != nil {
				t.Fatal(err)
			}
			setup := f.store.View().Setup
			if kind == "old-path" {
				setup.AppliedProvider.CatalogueDirectory = stringPointer(testState + "/catalogue")
			} else {
				e := a.CatalogueEvidence
				setup.Provider.CatalogueEvidence = e
			}
			data, err := encodeDocument(testHost, f.store.View().Revision, *setup)
			if err != nil {
				t.Fatal(err)
			}
			if _, reason := parseDocument(data, testHost); reason == "" {
				t.Fatal("noncanonical bundled document accepted")
			}
		})
	}
}

func TestFrozenBundledBindingsStayResolvedWhileDifferentRootIsDesired(t *testing.T) {
	f := bundledFixture(t)
	a := frozen(f)
	if err := f.store.ConfirmFrozen(a); err != nil {
		t.Fatal(err)
	}
	child := f.platform.child(testRoot, "project", 204)
	f.platform.dirs[testRoot].children = []Child{child}
	f.setRecords(record("project:synthetic", "synthetic", testRoot+"/project", "personal"))
	v := f.store.View()
	candidate := f.candidateFor(t, "project")
	result := must(f.store.RegisterCheckouts(v.Revision, v.Setup.Workspace.Root.RootID, []string{candidate}))
	if len(result.Registered) != 1 {
		t.Fatal("bundled record did not bind")
	}
	next := testRoot + "-next"
	f.platform.dir(next, 503)
	oldID := v.Setup.Workspace.Root.RootID
	pending := must(f.store.RegisterRoot(f.store.View().Revision, next, next, &oldID))
	if err := f.store.ConfirmFrozen(a); err != nil {
		t.Fatal(err)
	}
	if state := f.store.Check(pending).Bindings[result.Registered[0]]; state.State != StateResolved {
		t.Fatal("pending desired root invalidated applied binding", state)
	}
}
