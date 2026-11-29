//go:build !darwin || !cgo

package platform

import (
	"context"
	"github.com/jochenrieger/aid/internal/model"
	"testing"
)

func TestDefinitionInspectorUnsupportedBuild(t *testing.T) {
	out := NewDefinitionInspector().InspectDefinitions(context.Background())
	if out.Availability != model.Unsupported || out.Complete || out.Scope != nil || len(out.Entries) != 0 {
		t.Fatal("unsupported build claimed observations")
	}
}
