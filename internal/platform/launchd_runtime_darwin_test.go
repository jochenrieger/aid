//go:build darwin && cgo

package platform

import (
	"context"
	"github.com/jochenrieger/aid/internal/collect"
	"testing"
)

func TestSystemLaunchdRuntimeConstructionIsLazy(t *testing.T) {
	calls := 0
	inspector := NewSystemLaunchdRuntimeInspector(launchdTestRunner(func(context.Context, collect.Command) collect.CommandResult {
		calls++
		t.Fatal("constructor ran command")
		return collect.CommandResult{}
	}))
	if inspector == nil || calls != 0 {
		t.Fatal("lazy inspector construction failed")
	}
	// Do not invoke real account lookup or launchctl in default tests.
}
