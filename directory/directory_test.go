package directory_test

import (
	"context"
	"testing"
	"time"

	"github.com/jochenrieger/aid/directory"
)

func TestCollectRefusesInvalidProviderEntry(t *testing.T) {
	data, err := directory.Collect(t.Context(), func(context.Context) ([]map[string]any, time.Time, error) {
		return []map[string]any{{"name": "missing identity"}}, time.Now(), nil
	})
	if err == nil || data != nil {
		t.Fatal("invalid provider output could be published")
	}
}
