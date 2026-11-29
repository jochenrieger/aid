//go:build unix

package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/production"
	"github.com/jochenrieger/aid/internal/work"
)

func TestReconcileAcceptsBothFlagOrdersAndNeverFallsBack(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	catalogue := filepath.Join(base, "catalogue")
	if err := os.Mkdir(catalogue, 0700); err != nil {
		t.Fatal(err)
	}
	reader := work.New(work.Config{Directory: catalogue})
	expected, proved := reader.SourceContext()
	reader.Close()
	if !proved {
		t.Skip("native catalogue context unavailable")
	}
	previous := reconcileBound
	t.Cleanup(func() { reconcileBound = previous })
	calls := 0
	reconcileBound = func(ctx context.Context, stateDir, source, id string) (control.Envelope, string, error) {
		calls++
		if stateDir != filepath.Join(base, "state") || id != "synthetic-id" || source != expected {
			t.Fatal("reconcile did not use parsed actual source", stateDir, source, id)
		}
		return control.Envelope{Availability: control.AvailabilityOK}, source, nil
	}
	args := []string{"reconcile", "synthetic-id", "--state-dir", filepath.Join(base, "state"), "--work-catalogue", catalogue}
	if code := run(args, io.Discard, io.Discard); code != 0 || calls != 1 {
		t.Fatal(code, calls)
	}
	for _, proof := range []string{"", strings.Repeat("b", 64)} {
		reconcileBound = func(context.Context, string, string, string) (control.Envelope, string, error) {
			calls++
			return control.Envelope{}, proof, nil
		}
		if code := run(args, io.Discard, io.Discard); code != 1 {
			t.Fatal("missing/wrong bound proof accepted", code)
		}
	}
	reconcileBound = func(context.Context, string, string, string) (control.Envelope, string, error) {
		calls++
		return control.Envelope{}, expected, errors.New("verified epoch changed")
	}
	if code := run(args, io.Discard, io.Discard); code != 1 || calls != 4 {
		t.Fatal("epoch failure retried or ignored", code, calls)
	}
	if _, err := os.Stat(filepath.Join(base, "state")); !os.IsNotExist(err) {
		t.Fatal("reconcile CLI provisioned state")
	}
	// Without a fixed catalogue or saved workspace, reconcile proves none.
	reconcileBound = func(ctx context.Context, stateDir, source, id string) (control.Envelope, string, error) {
		if source != work.NoneContext() {
			t.Fatal("unexpected source for an unconfigured installation")
		}
		return control.Envelope{}, source, nil
	}
	if code := run(args[:4], io.Discard, io.Discard); code != 0 {
		t.Fatal("none bound reconcile refused", code)
	}
	if code := run([]string{"reconcile", "--state-dir", base, "synthetic-id"}, io.Discard, io.Discard); code != 0 {
		t.Fatal("flags before reconcile ID refused", code)
	}
	reconcileBound = func(context.Context, string, string, string) (control.Envelope, string, error) {
		return control.Envelope{}, "", errors.New("synthetic exchange failure")
	}
	var stderr bytes.Buffer
	if code := run(args, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), "synthetic exchange failure") {
		t.Fatal("reconcile exchange error masked", code, stderr.String())
	}
	reconcileBound = func(context.Context, string, string, string) (control.Envelope, string, error) {
		return control.Envelope{}, "", &control.Error{Code: control.CodeUnavailable, Reason: control.ReasonSourceUnavailable}
	}
	stderr.Reset()
	if code := run(args, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), "supervisor source or epoch proof is unavailable") {
		t.Fatal("reconcile source-unavailable hint masked", code, stderr.String())
	}
	for _, bad := range [][]string{{"reconcile"}, {"reconcile", "synthetic-id", "extra"}, {"reconcile", "synthetic-id", "--work-catalogue", "relative"}} {
		if code := run(bad, io.Discard, io.Discard); code == 0 {
			t.Fatal("bad reconcile accepted", bad)
		}
	}
}

// The command line only: the supervisor and the anchor role are replaced, so
// nothing is served, started or read.
func TestServeTakesOneExplicitCatalogueDirectory(t *testing.T) {
	type call struct{ stateDir, catalogue string }
	var calls []call
	previous := serve
	serve = func(stateDir, catalogue string, _ io.Writer, _ *Manifest) int {
		calls = append(calls, call{stateDir, catalogue})
		return 0
	}
	t.Cleanup(func() { serve = previous })
	var out, errout bytes.Buffer
	if status := run([]string{"serve", "--state-dir", "/synthetic/state", "--work-catalogue", "/synthetic/catalogue"}, &out, &errout); status != 0 || len(calls) != 1 ||
		calls[0] != (call{"/synthetic/state", "/synthetic/catalogue"}) {
		t.Fatalf("serve with a catalogue: %d %+v %s", status, calls, errout.String())
	}
	// Without the flag only enrolled servers are served; nothing is looked
	// for anywhere.
	if status := run([]string{"serve", "--state-dir", "/synthetic/state"}, &out, &errout); status != 0 || len(calls) != 2 || calls[1].catalogue != "" {
		t.Fatalf("serve without a catalogue: %d %+v", status, calls)
	}
	for _, directory := range []string{"relative/catalogue", "/synthetic/../catalogue", "/synthetic/catalogue/", "./catalogue"} {
		errout.Reset()
		if status := run([]string{"serve", "--state-dir", "/synthetic/state", "--work-catalogue", directory}, &out, &errout); status != 1 || len(calls) != 2 ||
			!strings.Contains(errout.String(), "--work-catalogue must be a clean absolute directory path") {
			t.Fatalf("%q: %d %s", directory, status, errout.String())
		}
	}
	// The flag belongs to serve alone.
	if status := run([]string{"status", "--state-dir", "/synthetic/state", "--work-catalogue", "/synthetic/catalogue"}, &out, &errout); status != 2 || len(calls) != 2 {
		t.Fatalf("catalogue with another command: %d", status)
	}
}

func TestAnchorRoleTakesNoArgument(t *testing.T) {
	entered := 0
	previous := anchor
	anchor = func() int { entered++; return 7 }
	t.Cleanup(func() { anchor = previous })
	var out, errout bytes.Buffer
	if status := run([]string{"anchor"}, &out, &errout); status != 7 || entered != 1 {
		t.Fatalf("anchor role: %d %d", status, entered)
	}
	// Nothing on the command line configures the role or names a command.
	for _, arguments := range [][]string{{"anchor", "sh"}, {"anchor", "--state-dir", "/synthetic/state"}, {"anchor", "-c", "synthetic"}} {
		if status := run(arguments, &out, &errout); status != 2 || entered != 1 {
			t.Fatalf("%v: %d %d", arguments, status, entered)
		}
	}
}

func TestVersionTakesNoArgument(t *testing.T) {
	var out, errout bytes.Buffer
	if status := run([]string{"version"}, &out, &errout); status != 0 || strings.Count(out.String(), "\n") != 1 || out.Len() < 2 {
		t.Fatalf("version: %d %q", status, out.String())
	}
	for _, arguments := range [][]string{{"version", "extra"}, {"version", "--state-dir", "/synthetic/state"}} {
		out.Reset()
		if status := run(arguments, &out, &errout); status != 2 || out.Len() != 0 {
			t.Fatalf("%v: %d %q", arguments, status, out.String())
		}
	}
}

// lockedBuffer collects the output of a hold that runs in another goroutine.
type lockedBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}

func TestHoldKeepsTheLockUntilItsInputEnds(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(base, "state")
	lockFile := filepath.Join(stateDir, "control", "supervisor.lock")
	if err = os.MkdirAll(filepath.Dir(lockFile), 0700); err != nil {
		t.Fatal(err)
	}
	os.Chmod(base, 0700)
	var out, errout bytes.Buffer
	if status := run([]string{"hold", "--state-dir", stateDir}, &out, &errout); status != 3 || out.String() != "missing\n" {
		t.Fatalf("missing: %d %q", status, out.String())
	}
	if _, err = os.Lstat(lockFile); !os.IsNotExist(err) {
		t.Fatal("hold created the lock file")
	}
	if err = os.WriteFile(lockFile, nil, 0600); err != nil {
		t.Fatal(err)
	}

	reader, writer := io.Pipe()
	previous := holdInput
	holdInput = reader
	t.Cleanup(func() { holdInput = previous })
	held := &lockedBuffer{}
	ended := make(chan int, 1)
	go func() { ended <- run([]string{"hold", "--state-dir", stateDir}, held, io.Discard) }()
	deadline := time.Now().Add(5 * time.Second)
	for held.String() != "held\n" {
		if time.Now().After(deadline) {
			t.Fatalf("no held: %q", held.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// A supervisor takes the same lock, so it is refused while held.
	file, err := os.OpenFile(lockFile, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		t.Fatal("the lock was free while held")
	}
	writer.Close()
	if status := <-ended; status != 0 {
		t.Fatalf("hold ended with %d", status)
	}
	// Released at end of input; a holder of the lock now makes hold busy.
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("lock not released: %v", err)
	}
	out.Reset()
	if status := run([]string{"hold", "--state-dir", stateDir}, &out, &errout); status != 1 || out.String() != "busy\n" {
		t.Fatalf("busy: %d %q", status, out.String())
	}
}

func TestCapabilitiesUseNoHostAndRejectFlags(t *testing.T) {
	var out, errout bytes.Buffer
	if code := run([]string{"capabilities"}, &out, &errout); code != 0 || errout.Len() != 0 {
		t.Fatal(code, errout.String())
	}
	var c production.Capabilities
	if json.Unmarshal(out.Bytes(), &c) != nil || c.Schema != "aid.capabilities/1" || c.Binary != "aid-control" || strings.Join(c.CatalogueModes, ",") != "none,external,bundled" {
		t.Fatal(out.String())
	}
	if code := run([]string{"capabilities", "--state-dir", "/must-not-open"}, io.Discard, io.Discard); code != 2 {
		t.Fatal("capabilities flags accepted")
	}
}

func run(args []string, stdout, stderr io.Writer) int { return Run(args, stdout, stderr, nil) }
