//go:build darwin && cgo

package platform

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"
)

// The shared child helper runs only the existing role entry point. Every
// signal below targets exactly the child this test created, never a host PID
// obtained by discovery.
func TestLiveExternalTreeSessionOfOwnChild(t *testing.T) {
	if os.Getenv("AID_LIVE_EXTERNAL_STOP") != "1" {
		t.Skip("set AID_LIVE_EXTERNAL_STOP=1 for created-child native verification")
	}
	control, why := NewExternalControl()
	if control == nil {
		t.Fatalf("unavailable: %s", why)
	}
	child := startExternalChild(t, "listen")
	child.port(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	p, r := control.Inspect(ctx, child.pid())
	if r != ExternalOK || p.Session <= 0 {
		t.Fatalf("session evidence result %v", r)
	}
	sid, err := SessionOf(child.pid())
	if err != nil || sid != p.Session {
		t.Fatal("native session differs")
	}
	rows, r := control.(ExternalTreeControl).Census(ctx)
	if r != ExternalOK {
		t.Fatalf("census %v", r)
	}
	found := false
	for _, row := range rows {
		if row.PID == child.pid() {
			found = row.PPID == os.Getpid() && row.Start.Equal(p.Identity.Start) && row.UID == int64(os.Getuid())
		}
	}
	if !found {
		t.Fatal("created child missing from topology")
	}
	if r = control.Signal(ctx, p.Identity, ExternalTerminate); r != ExternalOK {
		t.Fatalf("signal %v", r)
	}
	if child.exit(t) != syscall.SIGTERM {
		t.Fatal("created child did not terminate")
	}
}
