//go:build !windows

package catalogueworker

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
)

type noReads struct{}

func (noReads) OpenRoot(context.Context, string) (platform.Directory, platform.Outcome) {
	panic("invalid configuration touched filesystem")
}
func syntheticConfig() Config {
	proof := setupstore.Evidence{Device: 1, Inode: 2, Birth: "2026-10-16T00:00:00Z"}
	return Config{HostID: "host-synthetic", ProducerID: "pr_AAAAAAAAAAAAAAAAAAAAAA", RootID: "rt_AAAAAAAAAAAAAAAAAAAAAA", WorkspaceRoot: "/synthetic/workspace", StateDirectory: "/synthetic/state", CatalogueDirectory: "/synthetic/state/catalogue-providers/pr_AAAAAAAAAAAAAAAAAAAAAA/catalogue", RootEvidence: proof, CatalogueEvidence: proof}
}
func TestInvalidRegistrationDoesNotTouchFilesystem(t *testing.T) {
	for _, kind := range []string{"missing-id", "producer-noncanonical", "root-noncanonical", "old-path", "relative", "wrong-catalogue", "inside-root", "cloud", "missing-evidence"} {
		t.Run(kind, func(t *testing.T) {
			cfg := syntheticConfig()
			switch kind {
			case "missing-id":
				cfg.HostID = ""
			case "producer-noncanonical":
				cfg.ProducerID = "pr_AAAAAAAAAAAAAAAAAAAAAB"
			case "root-noncanonical":
				cfg.RootID = "rt_AAAAAAAAAAAAAAAAAAAAAB"
			case "old-path":
				cfg.CatalogueDirectory = "/synthetic/state/catalogue"
			case "relative":
				cfg.WorkspaceRoot = "relative"
			case "wrong-catalogue":
				cfg.CatalogueDirectory = "/external"
			case "inside-root":
				cfg.WorkspaceRoot = cfg.StateDirectory
			case "cloud":
				cfg.WorkspaceRoot = "/synthetic/Library/CloudStorage/work"
			case "missing-evidence":
				cfg.RootEvidence = setupstore.Evidence{}
			}
			if _, err := Open(context.Background(), cfg, Dependencies{Reader: noReads{}}); !errors.Is(err, ErrConfiguration) {
				t.Fatal(err)
			}
		})
	}
}
func TestUnsupportedNativeBuildStartsNothing(t *testing.T) {
	if r, _ := platform.SystemDirectoryReader(); r != nil {
		t.Skip("native descriptor bridge built")
	}
	if _, err := Open(context.Background(), syntheticConfig(), Dependencies{}); !errors.Is(err, ErrUnsupported) {
		t.Fatal("unsupported build did not refuse", err)
	}
}

func TestDarwinWorkerRefusesCaseVariantPaths(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Darwin exclusion policy")
	}
	cfg := syntheticConfig()
	cfg.WorkspaceRoot = "/synthetic/STATE/workspace"
	if cfg.valid() {
		t.Fatal("case-variant workspace inside state was accepted")
	}
	if !cloud("/synthetic/library/CLOUDSTORAGE/workspace") {
		t.Fatal("case-variant CloudStorage was accepted")
	}
	if within("/synthetic/Root", "/synthetic/root/file") {
		t.Fatal("alternate root spelling extended the worker's traversal grant")
	}
}
