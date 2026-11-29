package setupstore

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

type denySourceReader struct{ opens int }

func (r *denySourceReader) OpenRoot(context.Context, string) (platform.Directory, platform.Outcome) {
	r.opens++
	return nil, platform.Failed
}
func TestSourceDefaultAbsentAuthorityDeniesBeforeSourceOpen(t *testing.T) {
	f := newFixture(t)
	root := f.platform.dirs[testRoot].proof.Evidence()
	rid := must(NewID(PrefixRoot))
	cid := must(NewID(PrefixCandidate))
	f.store.core.ValuePtrLocked().Workspace.Root = &Root{RootID: rid, Path: testRoot, Evidence: root}
	for _, deps := range []*SourceDependencies{nil, {}, {Reader: &denySourceReader{}}, {Reader: &denySourceReader{}, Authority: func(context.Context) (SourceAuthority, error) { return SourceAuthority{Mode: ModeNone}, nil }}} {
		f.store.config.Source = deps
		if _, err := f.store.PreviewSource(context.Background(), SourceRequest{RootID: rid, CandidateID: cid, Project: validProject()}); !errors.Is(err, ErrSourceUnavailable) {
			t.Fatal("default authority accepted", err)
		}
		if deps != nil {
			if r, ok := deps.Reader.(*denySourceReader); ok && r.opens != 0 {
				t.Fatal("source opened before authority denial")
			}
		}
	}
}
func TestSourceUnavailableClosedAndExpiredNeverOpensSource(t *testing.T) {
	reader := &denySourceReader{}
	wantExpired, wantClosed := ErrPreviewExpired, ErrUnavailable
	if runtime.GOOS == "windows" {
		wantExpired, wantClosed = ErrSourceUnavailable, ErrSourceUnavailable
	}
	s := OpenMemory(Config{Source: &SourceDependencies{Reader: reader}})
	if _, err := s.ApplySource(context.Background(), "pv_unknown"); !errors.Is(err, wantExpired) {
		t.Fatal(err)
	}
	s.previews = map[string]*sourcePlan{"expired": {expires: time.Now().Add(-time.Minute)}}
	if _, err := s.ApplySource(context.Background(), "expired"); !errors.Is(err, wantExpired) {
		t.Fatal(err)
	}
	s.Close()
	if _, err := s.PreviewSource(context.Background(), SourceRequest{Project: validProject()}); !errors.Is(err, wantClosed) {
		t.Fatal(err)
	}
	if reader.opens != 0 {
		t.Fatal("unavailable/expired accessed source")
	}
}

func validProject() *ProjectFields {
	return &ProjectFields{Schema: "cag-project/2", Name: "Example", Kind: "personal", Org: "jr", Hosting: "local", Phase: "build", Cadence: "weekly", Importance: "normal", Entry: "README.md"}
}
func validFleet() *FleetFields {
	return &FleetFields{Classification: "project", DevelopmentState: "active", Note: "Explicit registration"}
}

func TestSourceWindowsRefusesWithoutDependencyCalls(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows refusal stub")
	}
	r := &denySourceReader{}
	calls := 0
	s := OpenMemory(Config{Source: &SourceDependencies{Reader: r, Authority: func(context.Context) (SourceAuthority, error) { calls++; return SourceAuthority{}, nil }}})
	defer s.Close()
	if _, err := s.PreviewSource(context.Background(), SourceRequest{Project: validProject()}); !errors.Is(err, ErrSourceUnavailable) {
		t.Fatal(err)
	}
	if _, err := s.ApplySource(context.Background(), "pv_synthetic"); !errors.Is(err, ErrSourceUnavailable) {
		t.Fatal(err)
	}
	if calls != 0 || r.opens != 0 {
		t.Fatal("unsupported authoring called dependencies")
	}
}
