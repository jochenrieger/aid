//go:build !windows

package catalogueworker

import (
	"context"
	"time"

	catalogue "github.com/jochenrieger/aid/internal/catalogue"
	"github.com/jochenrieger/aid/internal/platform"
)

// Owner-dependent injection seams stay in this platform-selected file. The
// production API uses Dependencies{}; Windows has only inert local seams.
// Engine is the unchanged owner API. Open uses the pinned real engine by default.
type Engine interface {
	Collect(context.Context, catalogue.Request) (catalogue.Result, error)
	CaptureFailure(context.Context, string, catalogue.Object, string) (catalogue.Result, error)
}

// EngineFactory receives the confined filesystem and the same injected clock.
// It must not retain access after its calls return.
type EngineFactory func(catalogue.FileSystem, func() time.Time) (Engine, error)

// Dependencies are local test seams. Nil fields use native primitives, the
// owner engine and the real clock. Fault must return only a synthetic error;
// errors are never propagated as messages. No fallback uses OSFileSystem.
type Dependencies struct {
	Reader          platform.DirectoryReader
	Clock           Clock
	Engine          EngineFactory
	Fault           func(string) error
	WorkspaceExtras func() ([]RootSpec, []ExplicitFolderSpec)
}
