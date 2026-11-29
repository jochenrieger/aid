package setupstore

import "github.com/jochenrieger/aid/internal/state"

// ReadSnapshot reads an existing strict setup document without provisioning
// state, acquiring its instance lock, repairing files or reading credentials.
// Missing is unavailable, never an applicable empty choice. The returned view
// owns its values and carries no mutation capability.
func ReadSnapshot(directory, hostID string) (View, error) {
	file, err := state.OpenSetup(directory)
	if err != nil {
		return View{}, ErrUnavailable
	}
	return readSnapshot(file, hostID)
}
func readSnapshot(file Persistence, hostID string) (View, error) {
	data, exists, err := file.Load()
	if err != nil || !exists {
		return View{}, ErrUnavailable
	}
	parsed, reason := parseDocument(data, hostID)
	if reason != "" {
		return View{}, ErrUnavailable
	}
	setup := parsed.Setup.clone()
	return View{Available: true, Persistent: true, Revision: parsed.Revision, Setup: &setup}, nil
}

// ConfirmFrozen confirms only a caller-proved immutable runtime selection.
// The caller owns the state instance lock and retained filesystem proof. This
// store checks value shape/topology, never derives authority from desired state.
func (s *Store) ConfirmFrozen(applied AppliedProvider) error {
	s.mutation.Lock()
	defer s.mutation.Unlock()
	// Decode a detached copy with the same strict shape as persisted values.
	data, err := encodeDocument(s.config.HostID, 1, Setup{Workspace: Workspace{}, AppliedProvider: &applied, Bindings: []Binding{}, Progress: Progress{LastStep: "prerequisites"}})
	if err != nil {
		return ErrUnavailable
	}
	parsed, reason := parseDocument(data, s.config.HostID)
	if reason != "" || !s.sameTopology(parsed.Setup.AppliedProvider) {
		return ErrUnavailable
	}
	a := parsed.Setup.AppliedProvider
	if a.Mode != ModeNone && s.running().ProducerID == "" {
		return ErrUnavailable
	}
	if a.Mode == ModeBundled && !s.fixedBundled(a) {
		return ErrUnavailable
	}
	s.core.Lock()
	usable, revision := s.core.WritableLocked(), s.core.RevisionLocked()
	current := s.core.ValueLocked().clone()
	s.core.Unlock()
	if !usable {
		return ErrUnavailable
	}
	// Equal confirmation is already durable; timestamps do not force writes.
	if current.AppliedProvider.SameRegistration(a) {
		return nil
	}
	_, err = s.mutateLocked(revision, func(setup *Setup) error {
		setup.AppliedProvider = a
		return nil
	})
	return err
}

// ConfirmBundledPrimary atomically verifies under the setup mutation lock that
// the current committed Setup still has expectRoot as primary root and the same
// desired bundled producer, persists applied, and invokes onCommit while still
// holding the mutation lock so no concurrent root removal can interleave.
func (s *Store) ConfirmBundledPrimary(applied AppliedProvider, expectRoot Root, onCommit func()) error {
	s.mutation.Lock()
	defer s.mutation.Unlock()
	data, err := encodeDocument(s.config.HostID, 1, Setup{Workspace: Workspace{}, AppliedProvider: &applied, Bindings: []Binding{}, Progress: Progress{LastStep: "prerequisites"}})
	if err != nil {
		return ErrUnavailable
	}
	parsed, reason := parseDocument(data, s.config.HostID)
	if reason != "" || !s.sameTopology(parsed.Setup.AppliedProvider) {
		return ErrUnavailable
	}
	a := parsed.Setup.AppliedProvider
	if a.Mode != ModeBundled || s.running().ProducerID == "" || !s.fixedBundled(a) || a.ProducerID == nil ||
		a.RootID == nil || *a.RootID != expectRoot.RootID ||
		a.WorkspaceRoot == nil || *a.WorkspaceRoot != expectRoot.Path ||
		a.RootEvidence == nil || *a.RootEvidence != expectRoot.Evidence {
		return ErrUnavailable
	}
	s.core.Lock()
	usable, revision := s.core.WritableLocked(), s.core.RevisionLocked()
	current := s.core.ValueLocked().clone()
	s.core.Unlock()
	if !usable {
		return ErrUnavailable
	}
	if current.Workspace.Root == nil ||
		current.Workspace.Root.RootID != expectRoot.RootID ||
		current.Workspace.Root.Path != expectRoot.Path ||
		current.Workspace.Root.Evidence != expectRoot.Evidence ||
		current.Provider == nil || current.Provider.Mode != ModeBundled ||
		current.Provider.ProducerID == nil || *current.Provider.ProducerID != *a.ProducerID ||
		current.Provider.RootID == nil || *current.Provider.RootID != expectRoot.RootID {
		return ErrChanged
	}
	if !current.AppliedProvider.SameRegistration(a) {
		if _, err = s.mutateLocked(revision, func(setup *Setup) error {
			setup.AppliedProvider = a
			return nil
		}); err != nil {
			return err
		}
	}
	if onCommit != nil {
		onCommit()
	}
	return nil
}

// SameRegistration compares the provider identity and evidence, ignoring confirmation time.
func (a *AppliedProvider) SameRegistration(b *AppliedProvider) bool {
	return a != nil && b != nil && a.Mode == b.Mode && equalString(a.ProducerID, b.ProducerID) &&
		equalString(a.CatalogueDirectory, b.CatalogueDirectory) && equalEvidence(a.CatalogueEvidence, b.CatalogueEvidence) &&
		equalString(a.RootID, b.RootID) && equalString(a.WorkspaceRoot, b.WorkspaceRoot) && equalEvidence(a.RootEvidence, b.RootEvidence)
}
