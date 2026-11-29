package catalogueworker

import (
	"context"

	"github.com/jochenrieger/aid/internal/platform"
)

// Dependencies retains the platform-neutral production seams. The owner engine
// seam is unavailable on Windows, as is bundled collection itself. Nothing in
// this stub invokes a dependency, validates a path or accesses the filesystem.
type Dependencies struct {
	Reader          platform.DirectoryReader
	Clock           Clock
	Fault           func(string) error
	WorkspaceExtras func() ([]RootSpec, []ExplicitFolderSpec)
}

// Worker is an unavailable bundled collector on Windows. Keeping its lifecycle
// methods lets portable consumers use the same production API without importing
// the owner engine or providing an alternate collection implementation.
type Worker struct{}

func Open(context.Context, Config, Dependencies) (*Worker, error) {
	return nil, ErrUnsupported
}

func (*Worker) Run(context.Context) error { return ErrUnsupported }
func (*Worker) Refresh() error            { return ErrUnsupported }
func (*Worker) LastError() error          { return ErrUnsupported }
func (*Worker) Close() error              { return nil }
