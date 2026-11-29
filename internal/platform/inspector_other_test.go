//go:build darwin && !cgo

package platform

import (
	"context"
	"testing"

	"github.com/jochenrieger/aid/internal/model"
)

// A macOS build without the bridge reports an unavailable source. It does not
// substitute the command collector.
func TestNativeSourceWithoutBridgeIsUnavailable(t *testing.T) {
	source := NativeSource(Config{Platform: "darwin", Inspector: SystemInspector()})
	spec := source.Spec()
	if spec.Disabled != model.Unavailable || spec.Reason != "native-bridge-not-built" || spec.ExecutablePath != nil {
		t.Fatal(spec)
	}
	if out := source.Collect(context.Background()); out.Availability != model.Unavailable || len(out.Processes) != 0 {
		t.Fatal(out)
	}
}
