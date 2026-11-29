package platform

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type launchdTestRunner func(context.Context, collect.Command) collect.CommandResult

func (f launchdTestRunner) Run(ctx context.Context, c collect.Command) collect.CommandResult {
	return f(ctx, c)
}
func runtimeTestConfig(run launchdTestRunner) LaunchdRuntimeConfig {
	return LaunchdRuntimeConfig{Runner: run, Account: func(context.Context) (int64, int64, error) { return 501, 501, nil }, Resolve: func(name string) (collect.Binary, error) {
		if name != "/bin/launchctl" {
			panic("unexpected executable")
		}
		return collect.Binary{Path: name, ResolvedPath: name}, nil
	}}
}
func TestLaunchdRuntimeExactCommandsAndDetachedPrivateOutput(t *testing.T) {
	body := []byte("private-authored-output")
	var calls []collect.Command
	inspector := NewLaunchdRuntimeInspector(runtimeTestConfig(func(ctx context.Context, c collect.Command) collect.CommandResult {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > LaunchdRuntimeTimeout || c.Timeout != 4*time.Second {
			t.Fatal("unbounded command")
		}
		calls = append(calls, c)
		return collect.CommandResult{Stdout: body, ExitCode: 0}
	}))
	if uid := inspector.VerifiedUID(context.Background()); uid.UID != 501 || uid.Availability != model.OK || len(calls) != 0 {
		t.Fatal("UID lookup executed command")
	}
	for _, kind := range []LaunchdRead{LaunchdList, LaunchdDisabled} {
		out := inspector.Read(context.Background(), kind, 501)
		if out.UID != 501 || out.Availability != model.OK || string(out.Answer.Stdout) != "private-authored-output" {
			t.Fatal("read unavailable")
		}
		out.Answer.Stdout[0] = 'X'
		if body[0] != 'p' {
			t.Fatal("runner buffer aliased")
		}
		encoded, _ := json.Marshal(out)
		if string(encoded) != "{}" {
			t.Fatal("raw inspection serialized")
		}
	}
	want := [][]string{{"list"}, {"print-disabled", "gui/501"}}
	for i, c := range calls {
		if c.Binary.Path != "/bin/launchctl" || c.Binary.ResolvedPath != "/bin/launchctl" || !reflect.DeepEqual(c.Args, want[i]) {
			t.Fatal("command authority changed")
		}
	}
}
func TestLaunchdRuntimeMissingDependenciesAndRejectedUIDsNeverRun(t *testing.T) {
	var calls atomic.Int32
	valid := runtimeTestConfig(func(context.Context, collect.Command) collect.CommandResult {
		calls.Add(1)
		return collect.CommandResult{}
	})
	tests := []LaunchdRuntimeConfig{{}, {Runner: valid.Runner}, {Runner: valid.Runner, Account: valid.Account}, {Account: valid.Account, Resolve: valid.Resolve}}
	for _, pair := range [][2]int64{{0, 0}, {501, 0}, {-1, -1}, {2147483648, 2147483648}} {
		c := valid
		c.Account = func(context.Context) (int64, int64, error) { return pair[0], pair[1], nil }
		tests = append(tests, c)
	}
	c := valid
	c.Account = func(context.Context) (int64, int64, error) { return 0, 0, errors.New("private-account-failure") }
	tests = append(tests, c)
	for _, c := range tests {
		inspector := NewLaunchdRuntimeInspector(c)
		if inspector.VerifiedUID(context.Background()).Availability == model.OK || inspector.Read(context.Background(), LaunchdList, 501).Availability == model.OK {
			t.Fatal("invalid dependencies or UID accepted")
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid configuration ran command")
	}
	inspector := NewLaunchdRuntimeInspector(valid)
	for _, kind := range []LaunchdRead{2, 255} {
		if inspector.Read(context.Background(), kind, 501).Availability == model.OK {
			t.Fatal("unknown operation accepted")
		}
	}
	for _, uid := range []int64{0, -1, 502, 2147483648} {
		if inspector.Read(context.Background(), LaunchdList, uid).Availability == model.OK {
			t.Fatal("unverified UID accepted")
		}
	}
	if calls.Load() != 0 {
		t.Fatal("rejected operation ran command")
	}
}
func TestLaunchdRuntimeExecutableAndPostReadUIDChanges(t *testing.T) {
	var calls int
	valid := runtimeTestConfig(func(context.Context, collect.Command) collect.CommandResult {
		calls++
		return collect.CommandResult{Stdout: []byte("private-authored-output")}
	})
	for _, binary := range []collect.Binary{{}, {Path: "/fixture/launchctl", ResolvedPath: "/bin/launchctl"}, {Path: "/bin/launchctl", ResolvedPath: "/fixture/launchctl"}} {
		c := valid
		c.Resolve = func(string) (collect.Binary, error) { return binary, nil }
		if NewLaunchdRuntimeInspector(c).Read(context.Background(), LaunchdDisabled, 501).Availability == model.OK {
			t.Fatal("alternate executable accepted")
		}
	}
	if calls != 0 {
		t.Fatal("substituted executable ran")
	}
	for _, after := range [][2]int64{{502, 502}, {501, 0}, {0, 0}} {
		c := valid
		lookups := 0
		c.Account = func(context.Context) (int64, int64, error) {
			lookups++
			if lookups <= 2 {
				return 501, 501, nil
			}
			return after[0], after[1], nil
		}
		out := NewLaunchdRuntimeInspector(c).Read(context.Background(), LaunchdList, 501)
		if out.Availability != model.OutOfScope || out.UID != 0 || len(out.Answer.Stdout) != 0 {
			t.Fatal("changed UID supplied observations")
		}
	}
}

func TestLaunchdRuntimeUIDChangedDuringResolutionNeverRuns(t *testing.T) {
	uid := int64(501)
	calls := 0
	config := runtimeTestConfig(func(context.Context, collect.Command) collect.CommandResult {
		calls++
		return collect.CommandResult{}
	})
	config.Account = func(context.Context) (int64, int64, error) { return uid, uid, nil }
	config.Resolve = func(name string) (collect.Binary, error) {
		uid = 502
		return collect.Binary{Path: name, ResolvedPath: name}, nil
	}
	out := NewLaunchdRuntimeInspector(config).Read(context.Background(), LaunchdDisabled, 501)
	if out.Availability != model.OutOfScope || out.Code != "launchd-runtime-account-changed" || calls != 0 {
		t.Fatal("resolution-time UID change executed command")
	}
}
func TestLaunchdRuntimeFailureBoundsCancellationAndDeadline(t *testing.T) {
	for _, answer := range []collect.CommandResult{{Code: "private-failure"}, {ExitCode: 1}, {Stdout: make([]byte, collect.MaxStdout+1)}, {Stderr: make([]byte, collect.MaxStderr+1)}} {
		out := NewLaunchdRuntimeInspector(runtimeTestConfig(func(context.Context, collect.Command) collect.CommandResult { return answer })).Read(context.Background(), LaunchdList, 501)
		if out.Availability != model.Unavailable || len(out.Answer.Stdout) != 0 || len(out.Answer.Stderr) != 0 || strings.Contains(out.Code, "private") {
			t.Fatal("failed command published private output")
		}
	}
	calls := 0
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	inspector := NewLaunchdRuntimeInspector(runtimeTestConfig(func(context.Context, collect.Command) collect.CommandResult { calls++; return collect.CommandResult{} }))
	if inspector.VerifiedUID(ctx).Availability != model.Unavailable || inspector.Read(ctx, LaunchdList, 501).Availability != model.Unavailable || calls != 0 {
		t.Fatal("canceled read ran command")
	}
	ctx, cancel = context.WithCancel(context.Background())
	inspector = NewLaunchdRuntimeInspector(runtimeTestConfig(func(context.Context, collect.Command) collect.CommandResult {
		cancel()
		return collect.CommandResult{Stdout: []byte("late private answer")}
	}))
	if out := inspector.Read(ctx, LaunchdList, 501); out.Availability != model.Unavailable || len(out.Answer.Stdout) != 0 {
		t.Fatal("late canceled answer accepted")
	}
	ctx, cancel = context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	inspector = NewLaunchdRuntimeInspector(runtimeTestConfig(func(ctx context.Context, _ collect.Command) collect.CommandResult {
		<-ctx.Done()
		return collect.CommandResult{}
	}))
	if inspector.Read(ctx, LaunchdDisabled, 501).Availability != model.Unavailable {
		t.Fatal("deadline did not reject completion")
	}
}
func TestLaunchdRuntimePerKindOverlapAndIndependentReads(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	done := make(chan LaunchdRuntimeInspection, 2)
	inspector := NewLaunchdRuntimeInspector(runtimeTestConfig(func(context.Context, collect.Command) collect.CommandResult {
		entered <- struct{}{}
		<-release
		return collect.CommandResult{}
	}))
	go func() { done <- inspector.Read(context.Background(), LaunchdList, 501) }()
	<-entered
	if inspector.Read(context.Background(), LaunchdList, 501).Code != "launchd-runtime-overlap" {
		t.Fatal("overlapping same read accepted")
	}
	go func() { done <- inspector.Read(context.Background(), LaunchdDisabled, 501) }()
	<-entered
	close(release)
	for i := 0; i < 2; i++ {
		if (<-done).Availability != model.OK {
			t.Fatal("independent operation failed")
		}
	}
}
