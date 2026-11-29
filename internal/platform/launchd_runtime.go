package platform

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
)

const LaunchdRuntimeTimeout = 4 * time.Second
const launchctlExecutable = "/bin/launchctl"

type LaunchdRead uint8

const (
	LaunchdList LaunchdRead = iota
	LaunchdDisabled
)

// These private inspection types are not snapshot or diagnostic data.
type LaunchdUID struct {
	UID          int64              `json:"-"`
	Availability model.Availability `json:"-"`
	Code         string             `json:"-"`
}
type LaunchdRuntimeInspection struct {
	UID          int64                 `json:"-"`
	Availability model.Availability    `json:"-"`
	Code         string                `json:"-"`
	Answer       collect.CommandResult `json:"-"`
}
type LaunchdRuntimeInspector interface {
	VerifiedUID(context.Context) LaunchdUID
	Read(context.Context, LaunchdRead, int64) LaunchdRuntimeInspection
}
type LaunchdRuntimeConfig struct {
	Runner collect.CommandRunner
	// No defaults: synthetic construction never acquires host reads.
	Account func(context.Context) (uid, euid int64, err error)
	Resolve func(string) (collect.Binary, error)
}
type launchdRuntimeInspector struct {
	config LaunchdRuntimeConfig
	busy   [2]sync.Mutex
}

func NewLaunchdRuntimeInspector(config LaunchdRuntimeConfig) LaunchdRuntimeInspector {
	return &launchdRuntimeInspector{config: config}
}

func (s *launchdRuntimeInspector) VerifiedUID(parent context.Context) LaunchdUID {
	ctx, cancel := context.WithTimeout(parent, LaunchdRuntimeTimeout)
	defer cancel()
	return s.uid(ctx)
}
func (s *launchdRuntimeInspector) uid(ctx context.Context) LaunchdUID {
	fail := func(code string) LaunchdUID { return LaunchdUID{Availability: model.Unavailable, Code: code} }
	if ctx.Err() != nil {
		return fail("launchd-runtime-canceled")
	}
	if s.config.Runner == nil || s.config.Account == nil || s.config.Resolve == nil {
		return fail("launchd-runtime-inspector-missing")
	}
	uid, euid, err := s.config.Account(ctx)
	if ctx.Err() != nil {
		return fail("launchd-runtime-canceled")
	}
	if err != nil {
		return fail("launchd-runtime-account-unavailable")
	}
	if uid < 1 || uid > 2147483647 || euid != uid {
		return LaunchdUID{Availability: model.OutOfScope, Code: "launchd-runtime-account-out-of-scope"}
	}
	return LaunchdUID{UID: uid, Availability: model.OK}
}

func (s *launchdRuntimeInspector) Read(parent context.Context, kind LaunchdRead, expectedUID int64) LaunchdRuntimeInspection {
	fail := func(state model.Availability, code string) LaunchdRuntimeInspection {
		return LaunchdRuntimeInspection{Availability: state, Code: code}
	}
	if kind != LaunchdList && kind != LaunchdDisabled {
		return fail(model.Unavailable, "launchd-runtime-read-invalid")
	}
	if expectedUID < 1 || expectedUID > 2147483647 {
		return fail(model.OutOfScope, "launchd-runtime-account-out-of-scope")
	}
	if !s.busy[kind].TryLock() {
		return fail(model.Unavailable, "launchd-runtime-overlap")
	}
	defer s.busy[kind].Unlock()
	ctx, cancel := context.WithTimeout(parent, LaunchdRuntimeTimeout)
	defer cancel()
	before := s.uid(ctx)
	if before.Availability != model.OK {
		return fail(before.Availability, before.Code)
	}
	if before.UID != expectedUID {
		return fail(model.OutOfScope, "launchd-runtime-account-changed")
	}
	binary, err := s.config.Resolve(launchctlExecutable)
	if ctx.Err() != nil {
		return fail(model.Unavailable, "launchd-runtime-canceled")
	}
	if err != nil || binary.Path != launchctlExecutable || binary.ResolvedPath != launchctlExecutable {
		return fail(model.Unavailable, "launchd-runtime-executable-unavailable")
	}
	// Resolution can block. Recheck the account immediately before execution.
	ready := s.uid(ctx)
	if ready.Availability != model.OK {
		return fail(ready.Availability, ready.Code)
	}
	if ready.UID != before.UID {
		return fail(model.OutOfScope, "launchd-runtime-account-changed")
	}
	args := []string{"list"}
	if kind == LaunchdDisabled {
		args = []string{"print-disabled", "gui/" + strconv.FormatInt(before.UID, 10)}
	}
	answer := s.config.Runner.Run(ctx, collect.Command{Binary: binary, Args: args, Timeout: LaunchdRuntimeTimeout})
	if ctx.Err() != nil {
		return fail(model.Unavailable, "launchd-runtime-canceled")
	}
	after := s.uid(ctx)
	if after.Availability != model.OK {
		return fail(after.Availability, after.Code)
	}
	if after.UID != before.UID {
		return fail(model.OutOfScope, "launchd-runtime-account-changed")
	}
	if answer.Code != "" || answer.ExitCode != 0 {
		return fail(model.Unavailable, "launchd-runtime-command-unavailable")
	}
	if len(answer.Stdout) > collect.MaxStdout || len(answer.Stderr) > collect.MaxStderr {
		return fail(model.Unavailable, "launchd-runtime-output-limit")
	}
	// Detach even from an injected runner which reuses its buffers.
	answer.Stdout = append([]byte(nil), answer.Stdout...)
	answer.Stderr = append([]byte(nil), answer.Stderr...)
	if ctx.Err() != nil {
		return fail(model.Unavailable, "launchd-runtime-canceled")
	}
	return LaunchdRuntimeInspection{UID: before.UID, Availability: model.OK, Answer: answer}
}
