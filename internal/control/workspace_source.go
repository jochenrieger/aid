//go:build unix

package control

import (
	"context"
	"errors"
	"sync"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/work"
)

// WorkspaceSource follows only the applied bundled registration for the
// current primary workspace. It has no setup writer or dashboard credentials.
type WorkspaceSource struct {
	mu       sync.Mutex
	config   Config
	selected *catalogueprovider.Selection
	reader   *catalogueSource
	closed   bool
}

func (c *Config) UseWorkspaceSource() *WorkspaceSource {
	s := &WorkspaceSource{config: *c}
	c.Source = s
	return s
}

func (s *WorkspaceSource) release() {
	if s.reader != nil {
		s.reader.Close()
		s.selected.Close()
		s.reader, s.selected = nil, nil
	}
}

func (s *WorkspaceSource) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.release()
}

// current runs under mu. A nil reader with no error means source-free.
// The selector is taken from an applied registration. Desired state alone
// can never enable declarations. Changed identities refuse the held selection.
func (s *WorkspaceSource) current(ctx context.Context) (*catalogueSource, error) {
	if s.closed {
		return nil, catalogueprovider.ErrRefused
	}
	selected, err := catalogueprovider.ConfirmedWorkspace(ctx, s.config.StateDir, catalogueprovider.FilesystemDependencies{}, s.selected)
	if err != nil {
		return nil, err
	}
	if selected != s.selected {
		s.release()
		if selected != nil {
			reg := selected.Registration()
			s.selected = selected
			s.reader = s.config.sourceForReader(work.New(work.Config{Directory: reg.CatalogueDirectory, CatalogueEvidence: &reg.CatalogueEvidence}), false)
		}
	}
	return s.reader, nil
}

func (s *WorkspaceSource) SourceContext() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	src, err := s.current(context.Background())
	if err != nil {
		return "", false
	}
	if src == nil {
		return work.NoneContext(), true
	}
	return src.SourceContext()
}

func (s *WorkspaceSource) Resolve() ([]Installed, error) {
	return s.resolve(context.Background(), "")
}
func (s *WorkspaceSource) resolve(ctx context.Context, expected string) ([]Installed, error) {
	s.mu.Lock()
	src, err := s.current(ctx)
	s.mu.Unlock()
	if err != nil {
		return nil, errors.New("source-catalogue-unproved")
	}
	if src == nil {
		if expected != "" && expected != work.NoneContext() {
			return nil, catalogueprovider.ErrRefused
		}
		return nil, nil
	}
	if expected != "" && !src.sameSourceContext(expected) {
		return nil, catalogueprovider.ErrRefused
	}
	records, err := src.ResolveContext(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if after, err := s.current(ctx); err != nil || after != src {
		return nil, errors.New("source-catalogue-unproved")
	}
	return records, nil
}

func (s *WorkspaceSource) catalogueBoundaries(root string) ([]string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	src, err := s.current(context.Background())
	if err != nil || src == nil {
		return nil, false
	}
	boundaries, known := src.boundariesFor(root, true)
	// A switch can remove the project itself. Its old subdirectories then
	// have no proved boundaries in the active catalogue.
	if !known {
		return nil, false
	}
	after, err := s.current(context.Background())
	return boundaries, err == nil && after == src
}
func (s *WorkspaceSource) nestedCurrent(n *nestedDDEV) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	src, err := s.current(context.Background())
	return err == nil && src != nil && src.nestedCurrent(n)
}
