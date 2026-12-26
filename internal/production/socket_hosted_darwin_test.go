package production

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/state"
)

// Only the disposable hosted installer job supplies this bundle. Local tests
// must never contact an installed service, even on a developer's Mac.
func TestHostedDashboardPortReservation(t *testing.T) {
	bundle := os.Getenv("AID_HOSTED_SOCKET_UPDATE")
	if bundle == "" || os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" || os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("requires the hosted macOS installer job")
	}
	h, err := NewSystem()
	if err != nil {
		t.Fatal(err)
	}
	o := Operator{Host: h}
	s, _, err := o.readDefinition(Dashboard, h.Paths.Definition(Dashboard))
	if err != nil || s.Version != 4 || s.Port != 43140 {
		t.Fatal("expected hosted v4 dashboard on 43140", err)
	}
	token, err := state.ReadOperatorToken(s.State)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	before, err := o.runtimeProof(ctx, s.Port, token)
	if err != nil || before == nil || before.Launch == "" {
		t.Fatal("missing initial launch identity", err)
	}

	// Run one continuous rival through the crash, respawn and CLI operations.
	started, stop, done := make(chan struct{}), make(chan struct{}), make(chan int)
	go func() {
		attempts := 0
		defer func() { done <- attempts }()
		for {
			l, err := net.Listen("tcp4", "127.0.0.1:43140")
			if l != nil {
				l.Close()
			}
			if err == nil {
				t.Errorf("rival bind succeeded on attempt %d", attempts)
				if attempts == 0 {
					close(started)
				}
				return
			}
			if errors.Is(err, syscall.ENOBUFS) {
				// Tight socket creation on a small hosted VM can briefly hit
				// kernel buffer backpressure; back off without ending the race.
				select {
				case <-stop:
					if attempts == 0 {
						close(started)
					}
					return
				case <-time.After(5 * time.Millisecond):
				}
				continue
			}
			if attempts == 0 {
				close(started)
			}
			if !errors.Is(err, syscall.EADDRINUSE) {
				t.Errorf("rival bind: %v", err)
				return
			}
			attempts++
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Microsecond):
			}
		}
	}()
	defer func() {
		close(stop)
		attempts := <-done
		t.Logf("%d rival binds returned EADDRINUSE", attempts)
		if attempts < 100 {
			t.Errorf("expected at least 100 rival EADDRINUSE binds, got %d", attempts)
		}
	}()
	<-started
	if r := o.command(ctx, "/bin/launchctl", "kill", "SIGKILL", o.dashboardTarget()); !success(r) {
		t.Fatal(commandFailure("crash dashboard", r))
	}
	ok, err := o.wait(ctx, 15*time.Second, func() (bool, error) {
		after, err := o.runtimeProof(ctx, s.Port, token)
		return err == nil && after != nil && after.Launch != "" && after.Launch != before.Launch, nil
	})
	if !ok || err != nil {
		t.Fatal("dashboard did not respawn after SIGKILL", err)
	}

	aid := filepath.Join(bundle, "bin", "aid")
	jobs := [][]string{{"restart", "dashboard"}, {"update", "--bundle", bundle}, {"rollback", "dashboard"}, {"rollback", "dashboard"}}
	for _, args := range jobs {
		cmd := exec.CommandContext(ctx, aid, append([]string{"service"}, args...)...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			t.Fatal(args[0], err)
		}
	}
}
