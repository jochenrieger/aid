package catalogueworker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

type forbiddenReader struct{}

func (forbiddenReader) OpenRoot(context.Context, string) (platform.Directory, platform.Outcome) {
	panic("unavailable worker accessed the filesystem")
}

type forbiddenClock struct{}

func (forbiddenClock) Now() time.Time { panic("unavailable worker used the clock") }
func (forbiddenClock) NewTimer(time.Duration) Timer {
	panic("unavailable worker started a timer")
}

func TestWindowsWorkerIsExplicitlyUnavailable(t *testing.T) {
	deps := Dependencies{
		Reader: forbiddenReader{},
		Clock:  forbiddenClock{},
		Fault:  func(string) error { panic("unavailable worker attempted publication") },
	}
	worker, err := Open(context.Background(), Config{}, deps)
	if worker != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatal("Windows Open must report unavailable without effects", err)
	}
	// Even a zero value cannot start work. Close remains safe and idempotent.
	var unavailable Worker
	for _, err := range []error{unavailable.Run(context.Background()), unavailable.Refresh(), unavailable.LastError()} {
		if !errors.Is(err, ErrUnsupported) {
			t.Fatal("Windows lifecycle did not report unavailable", err)
		}
	}
	if unavailable.Close() != nil || unavailable.Close() != nil {
		t.Fatal("unavailable worker could not close")
	}
}
