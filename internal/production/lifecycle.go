package production

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

type gate struct {
	epoch   string
	release func() error
	alive   func() bool
}

func emptyGate() gate {
	return gate{release: func() error { return nil }, alive: func() bool { return true }}
}
func (g gate) check() error {
	if g.alive == nil || !g.alive() {
		return refusal("the owned hold helper ended before the protected change")
	}
	return nil
}
func (o *Operator) countReceipts() (int, error) {
	p := filepath.Join(o.Host.Paths.State, "control", "receipts")
	if !exists(p) {
		return 0, nil
	}
	if !privateDirectory(p, o.Host.Account.UID) {
		return 0, refusal("run receipt directory is unsafe")
	}
	file, err := os.Open(p)
	if err != nil {
		return 0, refusal("run receipts could not be counted")
	}
	defer file.Close()
	count := 0
	for {
		entries, err := file.ReadDir(256)
		count += len(entries)
		if count > 10000 {
			return 0, refusal("run receipt count exceeds the safe bound; nothing was changed")
		}
		if err == io.EOF {
			return count, nil
		}
		if err != nil {
			return 0, refusal("run receipts could not be counted")
		}
	}
}
func (o *Operator) readEpoch() (int, string, error) {
	p := filepath.Join(o.Host.Paths.State, "control", "supervisor.json")
	data, e := readOptional(p, 64*1024, o.Host.Account.UID, 0600)
	if e != nil || data == nil {
		return 0, "", refusal("supervisor epoch metadata is unsafe or missing")
	}
	// The operator uses only the schema, pid and epoch, not the executable or
	// other private receipt identity. Unknown versioned fields stay allowed.
	var record struct {
		Schema string `json:"schema"`
		Epoch  string `json:"epoch"`
		PID    int    `json:"pid"`
	}
	var fields map[string]json.RawMessage
	if strictJSON(data, &fields) != nil || json.Unmarshal(data, &record) != nil || record.Schema != "aid.control.epoch/v1" || record.PID <= 0 || record.PID > 2147483647 || record.Epoch == "" || len(record.Epoch) > 256 {
		return 0, "", refusal("supervisor epoch receipt is invalid")
	}
	return record.PID, record.Epoch, nil
}
func (o *Operator) controlGate(ctx context.Context, binary string, allowMissing bool) (gate, error) {
	status := o.statusControl(ctx, binary)
	pid := 0
	if status.Availability == "ok" {
		count, e := o.countReceipts()
		if e != nil {
			return gate{}, e
		}
		if count > 0 {
			return gate{}, refusal("%d run receipts exist. Stop those runs from Work, or reconcile unresolved runs with aid-control reconcile, then retry. Nothing was changed.", count)
		}
		var epoch string
		pid, epoch, e = o.readEpoch()
		if e != nil || epoch != status.Epoch {
			return gate{}, refusal("the supervisor's epoch receipt does not match its answer. Nothing was changed")
		}
		o.log("control: asking the supervisor to end (aid-control shutdown)")
		_ = o.command(ctx, binary, "shutdown", "--state-dir", o.Host.Paths.State)
	}
	held := emptyGate()
	reached, e := o.wait(ctx, 20*time.Second, func() (bool, error) {
		if pid != 0 && o.Host.ProcessExists(pid) {
			return false, nil
		}
		h := o.Host.Hold(ctx, binary, o.Host.Paths.State)
		switch h.State {
		case "held":
			if h.Release == nil || h.Alive == nil || !h.Alive() {
				if h.Release != nil {
					_ = h.Release()
				}
				return false, refusal("hold helper gave no live proof")
			}
			held = gate{release: h.Release, alive: h.Alive}
			return true, nil
		case "missing":
			if allowMissing {
				return true, nil
			}
			return false, refusal("the supervisor's lock file is missing, so absence cannot be proven. Nothing was changed")
		case "busy", "silent":
			return false, nil
		default:
			return false, refusal("the supervisor's lock file is unsafe. Nothing was changed")
		}
	})
	if e != nil {
		return gate{}, e
	}
	if !reached {
		if pid != 0 {
			return gate{}, refusal("the supervisor did not end within 20 seconds; a run accepted after the receipt count makes it refuse. Nothing was changed")
		}
		return gate{}, refusal("a supervisor holds the control lock but gives no verified answer (%s). It may be starting or ending. Nothing was changed; the operator never signals it", status.Reason)
	}
	if status.Availability == "ok" {
		held.epoch = status.Epoch
	}
	o.log("control: lock held, no supervisor owns the state")
	return held, nil
}

func jobAbsent(r Result) bool { return r.Err == nil && (r.Code == 3 || r.Code == 113) }

func (o *Operator) launch(ctx context.Context, action string, j Job) error {
	if !validJob(j) || (action != "bootstrap" && action != "bootout") {
		return refusal("invalid launch operation")
	}
	args := []string{action, "gui/" + itoa(o.Host.Account.UID)}
	if action == "bootstrap" {
		if e := o.fault("bootstrap"); e != nil {
			return e
		}
		// launchctl bootout returns before launchd has finished removing the
		// job; a bootstrap in that window fails with EINPROGRESS (launchctl
		// exit 5). Only bootstraps wait, so removal and cleanup never do.
		if at, ok := o.removedAt[j]; ok {
			if wait := bootoutSettle - o.Host.Now().Sub(at); wait > 0 {
				if e := o.Host.Sleep(ctx, wait); e != nil {
					return e
				}
			}
		}
		args = append(args, o.Host.Paths.Definition(j))
	} else {
		args[1] += "/" + j.Label()
	}
	r := o.command(ctx, "/bin/launchctl", args...)
	if !success(r) && !(action == "bootout" && jobAbsent(r)) {
		return commandFailure("launchctl "+action+" of "+j.Label(), r)
	}
	o.log("%s: %s", j, action)
	if action == "bootout" && success(r) {
		if o.removedAt == nil {
			o.removedAt = map[Job]time.Time{}
		}
		o.removedAt[j] = o.Host.Now()
	}
	return nil
}

// bootoutSettle is how long a bootstrap waits after this operator removed the
// same job, giving launchd time to finish the removal.
const bootoutSettle = time.Second

func (o *Operator) ready(ctx context.Context, j Job, s Spec, epochBefore string) (bool, error) {
	if e := o.fault("readiness"); e != nil {
		return false, e
	}
	return o.wait(ctx, 15*time.Second, func() (bool, error) {
		if s.Version >= 3 {
			return o.selectedReady(ctx, j, s, epochBefore)
		}
		if j == Dashboard {
			h := o.health(ctx, s.effectivePort())
			return h != nil && h.Revision == s.Revision() && h.Modified != nil && !*h.Modified, nil
		}
		status := o.statusControl(ctx, s.Binary(Control))
		return status.Availability == "ok" && status.Epoch != "" && status.Epoch != epochBefore, nil
	})
}
func (o *Operator) takeDown(ctx context.Context, j Job, s Spec, recovering bool) (gate, error) {
	if j == Control {
		g, e := o.controlGate(ctx, s.Binary(Control), false)
		if e != nil {
			return g, e
		}
		if e = g.check(); e == nil {
			e = o.launch(ctx, "bootout", Control)
		}
		if e != nil {
			_ = g.release()
			return gate{}, e
		}
		return g, nil
	}
	if e := o.stopDashboard(ctx, s, recovering); e != nil {
		return gate{}, e
	}
	port := s.effectivePort()
	free, e := o.wait(ctx, 10*time.Second, func() (bool, error) { return o.probePort(ctx, port), nil })
	if e != nil {
		return gate{}, e
	}
	if !free && !recovering {
		be := o.launch(ctx, "bootstrap", Dashboard)
		ready := false
		if be == nil {
			ready, _ = o.ready(ctx, Dashboard, s, "")
		}
		return gate{}, refusal("127.0.0.1:%d stayed taken after dashboard bootout; the unchanged definition was bootstrapped again (ready=%t)", port, ready)
	}
	return emptyGate(), nil
}

// activate captures BOTH files before taking a job down. Recovery compares
// actual bytes after each fault, including a failed sync after rename. A job
// is always bootstrapped only after the hold helper ended.
func (o *Operator) activate(ctx context.Context, j Job, kind string, next Spec) error {
	p := o.Host.Paths
	current, captured, e := o.readDefinition(j, p.Definition(j))
	if e != nil {
		return e
	}
	previous, e := readOptional(p.Previous(j), DefinitionLimit, o.Host.Account.UID, 0600)
	if e != nil {
		return e
	}
	if previous != nil {
		if _, e = ParseDefinition(previous, p, j); e != nil {
			return refusal("previous definition was edited outside the operations")
		}
	}
	data := captured
	switch kind {
	case "restart":
		next = current
	case "write":
		data, e = RenderDefinition(p, j, next)
	case "rollback":
		if previous == nil {
			return refusal("%s: no previous definition to roll back to", j)
		}
		next, e = ParseDefinition(previous, p, j)
		data = previous
	default:
		return refusal("invalid activation")
	}
	if e != nil {
		return e
	}
	keepSocket := current.Version == 4 && next.Version == 4 && current.effectivePort() == next.effectivePort()
	if _, e = o.preflight(ctx, j, next, false); e != nil {
		return e
	}
	// Recovery keeps the verified starting definition even if its optional
	// runtime paths disappeared. The requested target passed start preflight.
	if _, e = o.trustedDefinition(ctx, j, current, false); e != nil {
		return e
	}
	restore := func() []error {
		failures := []error{}
		if !equalOptional(p.Definition(j), captured, o.Host.Account.UID, current.definitionMode()) {
			e := o.fault("restore")
			if e == nil {
				e = o.atomic(p.Definition(j), captured, current.definitionMode(), "", "")
			}
			if e != nil {
				failures = append(failures, e)
			}
		}
		if !equalOptional(p.Previous(j), previous, o.Host.Account.UID, 0600) {
			var e error
			if previous == nil {
				e = os.Remove(p.Previous(j))
				if errors.Is(e, os.ErrNotExist) {
					e = nil
				}
			} else {
				e = o.atomic(p.Previous(j), previous, 0600, "", "")
			}
			if e != nil {
				failures = append(failures, e)
			}
		}
		return failures
	}
	describe := func(file string, mode os.FileMode) string {
		if equalOptional(file, captured, o.Host.Account.UID, mode) {
			return "starting definition (" + current.Revision() + ")"
		}
		if file == p.Definition(j) {
			mode = next.definitionMode()
		}
		if equalOptional(file, data, o.Host.Account.UID, mode) {
			return "target definition (" + next.Revision() + ")"
		}
		if equalOptional(file, previous, o.Host.Account.UID, mode) {
			return "starting previous definition"
		}
		return "unreadable or another definition"
	}
	upAgain := func(epoch string, failures []error) string {
		var actual *Spec
		if equalOptional(p.Definition(j), captured, o.Host.Account.UID, current.definitionMode()) {
			actual = &current
		} else if equalOptional(p.Definition(j), data, o.Host.Account.UID, next.definitionMode()) {
			actual = &next
		}
		ready := false
		started := false
		if actual != nil {
			if identity, err := o.start(ctx, j, *actual, keepSocket, epoch); err == nil {
				started = true
				ready, _ = o.ready(ctx, j, *actual, identity)
			}
		}
		if len(failures) == 0 && actual == &current {
			return "Starting definitions restored; started=" + boolText(started) + ", ready=" + boolText(ready) + "."
		}
		return "Recovery incomplete: definition holds " + describe(p.Definition(j), current.definitionMode()) + "; previous holds " + describe(p.Previous(j), 0600) + "; started=" + boolText(started) + ", ready=" + boolText(ready) + ". Inspect aid service status."
	}
	if o.beforeChange != nil {
		if e := o.beforeChange(ctx); e != nil {
			return e
		}
		o.beforeChange = nil
	}
	stop := func(s Spec, recovering bool) (gate, error) {
		if keepSocket {
			return emptyGate(), nil
		}
		return o.takeDown(ctx, j, s, recovering)
	}
	down, e := stop(current, false)
	if e != nil {
		return e
	}
	early := func() error {
		if e := down.check(); e != nil {
			return e
		}
		if e := o.rotateLog(j); e != nil {
			return e
		}
		if kind == "restart" {
			return nil
		}
		if e := o.fault("previous-copy"); e != nil {
			return e
		}
		if e := down.check(); e != nil {
			return e
		}
		if e := o.atomic(p.Previous(j), captured, 0600, "", ""); e != nil {
			return e
		}
		if e := o.fault("temp-write"); e != nil {
			return e
		}
		if e := down.check(); e != nil {
			return e
		}
		return o.atomic(p.Definition(j), data, next.definitionMode(), "definition-rename", "definition-sync")
	}()
	var restoreErrors []error
	if early != nil {
		if down.check() == nil {
			restoreErrors = restore()
		} else {
			restoreErrors = []error{refusal("hold proof lost; no restoration attempted")}
		}
	}
	releaseErr := down.release()
	if releaseErr != nil {
		return refusal("%s: hold helper release failed; no bootstrap attempted", j)
	}
	if early != nil {
		return refusal("%s: %v. %s", j, early, upAgain(down.epoch, restoreErrors))
	}
	identity, failure := o.start(ctx, j, next, keepSocket, down.epoch)
	if failure == nil {
		ok, err := o.ready(ctx, j, next, identity)
		failure = err
		if failure == nil && !ok {
			failure = refusal("target did not become ready within 15 seconds")
		}
	}
	if failure == nil {
		return nil
	}
	o.log("%s: target failed; restoring captured definitions", j)
	again, e := stop(next, true)
	if e != nil {
		if j == Dashboard {
			return refusal("%s: %v. Cleanup failed (%v); the new definition is retained; the job may be unloaded", j, failure, e)
		}
		return refusal("%s: %v. Cleanup failed (%v); the job stays under the new definition", j, failure, e)
	}
	if e = again.check(); e == nil {
		restoreErrors = restore()
	} else {
		restoreErrors = []error{e}
	}
	if again.release() != nil {
		return refusal("%s: recovery hold helper did not end; no bootstrap attempted", j)
	}
	return refusal("%s: %v. %s", j, failure, upAgain(again.epoch, restoreErrors))
}
