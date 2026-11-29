//go:build !darwin || !cgo

package platform

import (
	"context"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"testing"
)

func TestSystemLaunchdRuntimeUnsupportedDoesNotRun(t *testing.T) {
	inspector := NewSystemLaunchdRuntimeInspector(launchdTestRunner(func(context.Context, collect.Command) collect.CommandResult {
		t.Fatal("unsupported inspector ran command")
		return collect.CommandResult{}
	}))
	if inspector.VerifiedUID(context.Background()).Availability != model.Unsupported {
		t.Fatal("UID stub not unsupported")
	}
	for _, kind := range []LaunchdRead{LaunchdList, LaunchdDisabled, 255} {
		if out := inspector.Read(context.Background(), kind, 501); out.Availability != model.Unsupported || len(out.Answer.Stdout) != 0 {
			t.Fatal("unsupported read supplied observations")
		}
	}
}
