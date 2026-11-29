package platform

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
)

// commands observes through ps and lsof. It is the independent reference for
// live verification and is never scheduled by the dashboard.
type commands struct {
	config   Config
	spec     collect.SourceSpec
	ps, lsof collect.Binary
	uid      int64
	bootState
}

// CommandSource returns the command-based native observation used as the live
// verification reference. NativeSource is the production source.
func CommandSource(c Config) collect.Source {
	spec := collect.SourceSpec{ID: "native", Interval: 5 * time.Second, Timeout: 4 * time.Second, Coverage: "current-user-observable"}
	if c.platform() != "darwin" {
		spec.Disabled = model.Unsupported
		spec.Reason = "unsupported-platform"
		return collect.Stub{Definition: spec}
	}
	if c.Resolve == nil {
		c.Resolve = collect.ResolveBinary
	}
	c.defaults()
	ps, e1 := c.Resolve("ps")
	lsof, e2 := c.Resolve("lsof")
	if e1 != nil || e2 != nil {
		spec.Disabled = model.Unavailable
		spec.Reason = "executable-unavailable"
		return collect.Stub{Definition: spec}
	}
	spec.ExecutablePath = model.Pointer(ps.Path)
	spec.ResolvedExecutablePath = model.Pointer(ps.ResolvedPath)
	return &commands{config: c, spec: spec, ps: ps, lsof: lsof, uid: c.uid(), bootState: bootState{reader: c.BootReader, identity: c.Identity}}
}
func (s *commands) Spec() collect.SourceSpec { return s.spec }
func (s *commands) run(ctx context.Context, b collect.Binary, args ...string) collect.CommandResult {
	return s.config.Runner.Run(ctx, collect.Command{Binary: b, Args: args, Timeout: s.spec.Timeout})
}
func usable(r collect.CommandResult, lsof bool) bool {
	return (r.Code == "" && r.ExitCode == 0) || (lsof && r.ExitCode == 1 && (r.Code == "command-exit" || r.Code == ""))
}
func diag(code string) model.Diagnostic {
	return model.Diagnostic{Code: code, Message: "Native metadata coverage is limited for this observation."}
}
func (s *commands) Collect(ctx context.Context) collect.Result {
	at := s.config.Now().UTC()
	out := collect.Result{Availability: model.OK, Complete: true, ObservedAt: at}
	s.initializeBoot()
	out.VerifiedBootID = s.boot
	if s.bootReason != "" {
		out.Diagnostics = append(out.Diagnostics, diag(s.bootReason))
	}
	ps := s.run(ctx, s.ps, "-axo", "pid=,ppid=,uid=,lstart=,comm=")
	if !usable(ps, false) {
		out.Availability = model.Unavailable
		out.Complete = false
		out.Diagnostics = append(out.Diagnostics, diag(commandCode(ps)))
		return out
	}
	processes, complete := parsePS(ps.Stdout, s.config.Identity, s.config.Host.ID, s.boot, s.namespace, s.uid, at)
	out.Processes = processes
	out.Complete = complete && len(ps.Stderr) == 0
	if !complete {
		out.Diagnostics = append(out.Diagnostics, diag("ps-malformed-record"))
	}
	if len(ps.Stderr) > 0 {
		out.Diagnostics = append(out.Diagnostics, diag("command-stderr"))
	}
	listenAt := s.config.Now().UTC()
	ls := s.run(ctx, s.lsof, "-nP", "-iTCP", "-sTCP:LISTEN", "-FpcuftnT")
	if !usable(ls, true) {
		out.Availability = model.Unavailable
		out.Complete = false
		out.Diagnostics = append(out.Diagnostics, diag(commandCode(ls)))
		return out
	}
	records, valid := parseListeners(ls.Stdout, s.uid)
	if !valid || len(ls.Stderr) > 0 || (ls.ExitCode == 1 && len(ls.Stdout) > 0) {
		out.Complete = false
		out.Diagnostics = append(out.Diagnostics, diag("lsof-partial-records"))
	}
	byPID := map[int]*model.Process{}
	for i := range out.Processes {
		byPID[out.Processes[i].PID] = &out.Processes[i]
	}
	selected := map[int]bool{}
	for _, r := range records {
		if p := byPID[r.pid]; p != nil && r.uidKnown && r.uid == s.uid {
			selected[r.pid] = true
		}
	}
	pids := make([]int, 0, len(selected))
	for pid := range selected {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	// Bound argv for the selected metadata batch. Unselected listeners remain visible.
	if len(pids) > 256 {
		for _, pid := range pids[256:] {
			delete(selected, pid)
			byPID[pid].CWDReason = model.Pointer("selected-metadata-limit")
		}
		pids = pids[:256]
		out.Diagnostics = append(out.Diagnostics, diag("selected-metadata-limit"))
	}
	confirmed := map[int]bool{}
	if len(pids) > 0 {
		names := make([]string, len(pids))
		for i, pid := range pids {
			names[i] = fmt.Sprint(pid)
		}
		selection := strings.Join(names, ",")
		cwd := s.run(ctx, s.lsof, "-nP", "-a", "-p", selection, "-d", "cwd", "-Fpn")
		// The second ps read follows both lsof samples and is limited to candidate
		// owners. Changed/missing start identity prevents a PID-only join.
		check := s.run(ctx, s.ps, "-p", selection, "-o", "pid=,ppid=,uid=,lstart=,comm=")
		if usable(check, false) {
			rows, ok := parsePS(check.Stdout, s.config.Identity, s.config.Host.ID, s.boot, s.namespace, s.uid, s.config.Now().UTC())
			if !ok || len(check.Stderr) > 0 {
				out.Diagnostics = append(out.Diagnostics, diag("identity-check-partial"))
			}
			for _, p := range rows {
				old := byPID[p.PID]
				if selected[p.PID] && old != nil && old.StartTime != nil && p.StartTime != nil && old.StartTime.Equal(*p.StartTime) && p.UID == old.UID && old.IdentityAuthoritative {
					confirmed[p.PID] = true
				}
			}
		} else {
			out.Diagnostics = append(out.Diagnostics, diag("identity-check-unavailable"))
		}
		if usable(cwd, true) {
			paths, ok := parseCWD(cwd.Stdout)
			if !ok || len(cwd.Stderr) > 0 {
				out.Diagnostics = append(out.Diagnostics, diag("cwd-partial"))
			}
			for pid, p := range byPID {
				if selected[pid] {
					if value, ok := paths[pid]; ok && confirmed[pid] && !strings.Contains(value, "\\") {
						p.CWD = model.Pointer(value)
						p.CWDReason = nil
					} else {
						reason := "process-gone-or-not-returned"
						if value, present := paths[pid]; present {
							if strings.Contains(value, "\\") {
								reason = "escaped-path-unverified"
							} else {
								reason = "identity-unconfirmed"
							}
						}
						p.CWDReason = &reason
					}
				}
			}
		} else {
			for pid := range selected {
				byPID[pid].CWDReason = model.Pointer("cwd-unavailable")
			}
			out.Diagnostics = append(out.Diagnostics, diag("cwd-unavailable"))
		}
	}
	seen := map[string]bool{}
	for _, r := range records {
		if r.uidKnown && r.uid != s.uid {
			continue
		}
		key := fmt.Sprint(r.pid, "/", r.family, "/", r.address, "/", r.port)
		if seen[key] {
			continue
		}
		seen[key] = true
		ownerKey := "unconfirmed/" + listenAt.Format(time.RFC3339Nano)
		if p := byPID[r.pid]; p != nil && confirmed[r.pid] {
			ownerKey = p.ID
		}
		l := model.Listener{ID: s.config.Identity.ID("listener", s.namespace, ownerKey, key), SourceID: "native", Protocol: "tcp", Family: r.family, Address: r.address, Port: r.port, ObservedAt: listenAt, ReportedNameProvenance: "lsof-c", ProcessReason: model.Pointer("identity-unconfirmed")}
		if r.name != "" {
			l.ReportedName = model.Pointer(r.name)
		} else {
			l.ReportedNameReason = model.Pointer("not-reported")
		}
		if p := byPID[r.pid]; p != nil && confirmed[r.pid] {
			l.ProcessID = model.Pointer(p.ID)
			l.ProcessReason = nil
			if l.ReportedName == nil && p.DisplayLabel != nil {
				l.ReportedName = p.DisplayLabel
				l.ReportedNameReason = nil
				l.ReportedNameProvenance = "ps-comm-confirmed-identity"
			}
		}
		out.Listeners = append(out.Listeners, l)
	}
	if !out.Complete {
		out.Availability = model.Partial
	}
	return out
}
func commandCode(r collect.CommandResult) string {
	if r.Code != "" {
		return r.Code
	}
	return "command-exit"
}
