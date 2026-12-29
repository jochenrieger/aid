package platform

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
)

// Outcome classifies one inspection read. A refused, vanished or bounded read
// is never reported as an empty success.
type Outcome int

const (
	Found   Outcome = iota
	Gone            // the process no longer exists or exposes no such data
	Denied          // the interface refused this caller
	Limited         // a work bound stopped the read; returned rows are partial
	Failed          // unexpected error for this read
	// Incompatible means the interface answered in a layout this build does
	// not know. Nothing from that scan is trustworthy.
	Incompatible
)

// RawProcess is one process table row as the operating system reports it.
type RawProcess struct {
	PID, PPID int
	UID       int64
	Start     time.Time // zero when not reported
	Command   []byte    // kernel command name, possibly truncated
	Defunct   bool      // positively observed zombie state, never an argv-read inference
}

// RawListener is one listening TCP socket of an inspected process.
type RawListener struct {
	Family  string // "IPv4" or "IPv6"
	Address string // address literal, never a resolved name
	Port    int
}

// RawIdentity is read again after the dependent reads of one process.
type RawIdentity struct {
	PPID  int
	UID   int64
	Start time.Time
	Name  []byte // kernel-registered process name
}

// Inspector is the per-OS boundary of NativeSource. It returns raw facts only;
// scope, identity confirmation, encoding and publication rules are shared.
// Every call must be bounded and must not start a subprocess. Calls take no
// context: cancellation is checked between calls, so one call is the longest
// uninterruptible step. An inspector is used by one collection at a time.
type Inspector interface {
	Backend() string
	// Processes lists the whole visible process table.
	Processes() ([]RawProcess, Outcome)
	// Label returns the process-controlled display label, argv[0] on Unix.
	Label(pid int) ([]byte, Outcome)
	Listeners(pid int) ([]RawListener, Outcome)
	Identity(pid int) (RawIdentity, Outcome)
	CWD(pid int) ([]byte, Outcome)
	// Executable returns the path the kernel reports for the running program.
	// No file is opened, statted or hashed.
	Executable(pid int) ([]byte, Outcome)
}

// maxListeners bounds published listeners and therefore owner metadata reads.
const maxListeners = 4096

type system struct {
	config Config
	spec   collect.SourceSpec
	uid    int64
	busy   sync.Mutex
	bootState
}

func (s *system) Spec() collect.SourceSpec { return s.spec }

func (s *system) Collect(ctx context.Context) collect.Result {
	at := s.config.Now().UTC()
	out := collect.Result{Availability: model.OK, Complete: true, ObservedAt: at}
	noted := map[string]bool{}
	note := func(code string) {
		if !noted[code] {
			noted[code] = true
			out.Diagnostics = append(out.Diagnostics, diag(code))
		}
	}
	unavailable := func(code string) collect.Result {
		return collect.Result{Availability: model.Unavailable, ObservedAt: at, Diagnostics: []model.Diagnostic{diag(code)}}
	}
	// The inspector owns reused buffers; a second collection must not enter.
	if !s.busy.TryLock() {
		return unavailable("collection-overlap")
	}
	defer s.busy.Unlock()
	if ctx.Err() != nil {
		return unavailable("collection-canceled")
	}
	inspector := s.config.Inspector
	s.initializeBoot()
	out.VerifiedBootID = s.boot
	if s.bootReason != "" {
		note(s.bootReason)
	}
	// A layout mismatch anywhere fails the whole scan instead of publishing
	// rows next to values that could not be read.
	const mismatch = "native-interface-mismatch"
	rows, outcome := inspector.Processes()
	if outcome == Incompatible {
		return unavailable(mismatch)
	}
	if outcome != Found {
		return unavailable("process-table-" + outcomeCode(outcome))
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].PID < rows[j].PID })
	seen := map[int]bool{}
	for _, row := range rows {
		if row.UID != s.uid {
			continue
		}
		if ctx.Err() != nil {
			return unavailable("collection-canceled")
		}
		if row.PID < 1 || row.PPID < 0 || seen[row.PID] {
			out.Complete = false
			note("process-record-invalid")
			continue
		}
		seen[row.PID] = true
		ppid := row.PPID
		p := model.Process{SourceID: "native", HostID: s.config.Host.ID, BootID: s.boot, PID: row.PID, PPID: &ppid, UID: row.UID, ExecutablePathReason: model.Pointer("not-selected"), CWDReason: model.Pointer("not-selected"), ObservedAt: at}
		naturalStart := "unknown"
		if row.Start.IsZero() {
			p.StartTimeReason = model.Pointer("start-time-unavailable")
			out.Complete = false
			note("process-start-unavailable")
		} else {
			start := row.Start.UTC()
			p.StartTime = &start
			p.IdentityAuthoritative = s.boot != nil
			naturalStart = start.Format(time.RFC3339Nano)
		}
		raw, labelOutcome := inspector.Label(row.PID)
		p.DisplayLabelProvenance = "process-argv0"
		if labelOutcome == Incompatible {
			return unavailable(mismatch)
		}
		if labelOutcome == Failed || labelOutcome == Limited {
			note("label-" + outcomeCode(labelOutcome))
		}
		// The label is read by PID alone. It is kept only when the process still
		// has the start identity of its table row afterwards.
		if labelOutcome == Found {
			current, outcome := inspector.Identity(row.PID)
			if outcome == Incompatible {
				return unavailable(mismatch)
			}
			if outcome == Failed || outcome == Limited {
				note("identity-check-unavailable")
			}
			if outcome != Found || row.Start.IsZero() || !current.Start.Equal(row.Start) || current.UID != row.UID {
				labelOutcome = Gone
			}
		}
		if row.Defunct {
			// The inspector observed a zombie in the process table. This authored
			// state marker is independent of any readable or unreadable argv label.
			p.DisplayLabelProvenance = "kernel-process-state"
			raw = []byte("<defunct>")
		} else if labelOutcome != Found || len(raw) == 0 {
			// ps shows the kernel command name in parentheses when the argument
			// area is unreadable or empty. Neither condition proves zombie state.
			p.DisplayLabelProvenance = "kernel-command-name"
			raw = nil
			if len(row.Command) > 0 {
				raw = append(append([]byte{'('}, row.Command...), ')')
			}
		}
		label := displayLabel(raw)
		if strings.TrimSpace(label) == "" {
			p.DisplayLabelReason = model.Pointer("not-reported")
		} else {
			if runes := []rune(label); len(runes) > 256 {
				label = string(runes[:256])
				p.DisplayLabelTruncated = true
			}
			p.DisplayLabel = &label
		}
		p.ID = s.identity.ID("process", s.namespace, strconv.Itoa(row.PID), naturalStart)
		out.Processes = append(out.Processes, p)
	}
	byPID := map[int]*model.Process{}
	for i := range out.Processes {
		byPID[out.Processes[i].PID] = &out.Processes[i]
	}
	// A listener bound during the scan keeps this earlier observation time.
	listenAt := s.config.Now().UTC()
	sockets := map[int][]RawListener{}
	owners := []int{}
	total := 0
	for i := range out.Processes {
		if ctx.Err() != nil {
			return unavailable("collection-canceled")
		}
		pid := out.Processes[i].PID
		found, outcome := inspector.Listeners(pid)
		switch outcome {
		case Found:
		case Gone:
			continue
		case Incompatible:
			return unavailable(mismatch)
		case Denied:
			// This process is in scope and its listeners are unknown, so the
			// scan does not cover every current-user listener.
			out.Complete = false
			note("listener-inspection-denied")
			continue
		default:
			out.Complete = false
			note("listener-inspection-" + outcomeCode(outcome))
		}
		if len(found) == 0 {
			continue
		}
		if total+len(found) > maxListeners {
			out.Complete = false
			note("listener-limit")
			found = found[:maxListeners-total]
			if len(found) == 0 {
				continue
			}
		}
		total += len(found)
		sockets[pid] = found
		owners = append(owners, pid)
	}
	// Owner metadata (working directory and executable path) is read before the
	// identity is read again. A changed or missing start identity prevents a
	// PID-only join. A process that owns no listener is not read.
	confirmed := map[int]bool{}
	names := map[int]string{}
	for _, pid := range owners {
		if ctx.Err() != nil {
			return unavailable("collection-canceled")
		}
		p := byPID[pid]
		cwd, cwdOutcome := inspector.CWD(pid)
		executable, executableOutcome := inspector.Executable(pid)
		identity, outcome := inspector.Identity(pid)
		if outcome == Incompatible || cwdOutcome == Incompatible || executableOutcome == Incompatible {
			return unavailable(mismatch)
		}
		switch outcome {
		case Found:
			// The name is read by PID too: it describes this owner only when the
			// start identity still matches. Confirmation also needs a verified boot.
			if p.StartTime != nil && p.StartTime.Equal(identity.Start) && identity.UID == p.UID {
				names[pid] = processName(identity.Name)
				confirmed[pid] = p.IdentityAuthoritative
			}
		case Gone, Denied:
		default:
			note("identity-check-unavailable")
		}
		switch {
		case cwdOutcome == Found && !confirmed[pid]:
			p.CWDReason = model.Pointer("identity-unconfirmed")
		case cwdOutcome == Found:
			if path, ok := cwdPath(cwd); ok {
				p.CWD = &path
				p.CWDReason = nil
			} else {
				p.CWDReason = model.Pointer("cwd-encoding-unsupported")
			}
		case cwdOutcome == Gone:
			p.CWDReason = model.Pointer("process-gone-or-not-returned")
		case cwdOutcome == Denied:
			p.CWDReason = model.Pointer("cwd-denied")
		default:
			p.CWDReason = model.Pointer("cwd-unavailable")
			note("cwd-unavailable")
		}
		// The executable path follows the same rules. It is published whole:
		// no length bound applies here, and a missing path leaves the source
		// complete.
		switch {
		case executableOutcome == Found && !confirmed[pid]:
			p.ExecutablePathReason = model.Pointer("identity-unconfirmed")
		case executableOutcome == Found:
			if path, ok := cwdPath(executable); ok {
				p.ExecutablePath = &path
				p.ExecutablePathReason = nil
			} else {
				p.ExecutablePathReason = model.Pointer("executable-encoding-unsupported")
			}
		case executableOutcome == Gone:
			p.ExecutablePathReason = model.Pointer("process-gone-or-not-returned")
		case executableOutcome == Denied:
			p.ExecutablePathReason = model.Pointer("executable-denied")
		default:
			p.ExecutablePathReason = model.Pointer("executable-unavailable")
			note("executable-unavailable")
		}
	}
	listed := map[string]bool{}
	for _, pid := range owners {
		p := byPID[pid]
		for _, r := range sockets[pid] {
			key := fmt.Sprint(pid, "/", r.Family, "/", r.Address, "/", r.Port)
			if listed[key] {
				continue
			}
			listed[key] = true
			ownerKey := "unconfirmed/" + listenAt.Format(time.RFC3339Nano)
			if confirmed[pid] {
				ownerKey = p.ID
			}
			l := model.Listener{ID: s.identity.ID("listener", s.namespace, ownerKey, key), SourceID: "native", Protocol: "tcp", Family: r.Family, Address: r.Address, Port: r.Port, ObservedAt: listenAt, ReportedNameProvenance: "kernel-process-name", ProcessReason: model.Pointer("identity-unconfirmed")}
			if names[pid] != "" {
				l.ReportedName = model.Pointer(names[pid])
			} else {
				l.ReportedNameReason = model.Pointer("not-reported")
			}
			if confirmed[pid] {
				l.ProcessID = model.Pointer(p.ID)
				l.ProcessReason = nil
				if l.ReportedName == nil && p.DisplayLabel != nil {
					l.ReportedName = p.DisplayLabel
					l.ReportedNameReason = nil
					l.ReportedNameProvenance = "process-label-confirmed-identity"
				}
			}
			out.Listeners = append(out.Listeners, l)
		}
	}
	if !out.Complete {
		out.Availability = model.Partial
	}
	return out
}

func outcomeCode(o Outcome) string {
	switch o {
	case Gone:
		return "gone"
	case Denied:
		return "denied"
	case Limited:
		return "limit"
	default:
		return "failed"
	}
}

// displayLabel keeps valid UTF-8 and writes ASCII control characters the way
// ps does, so an ASCII label equals the former ps output. Invalid bytes become
// U+FFFD. The label stays process-controlled text, never a path.
func displayLabel(raw []byte) string {
	var b strings.Builder
	for len(raw) > 0 {
		r, size := utf8.DecodeRune(raw)
		c := raw[0]
		switch {
		case r == utf8.RuneError && size == 1:
			b.WriteRune(utf8.RuneError)
		case size > 1:
			b.Write(raw[:size])
		case c == '\t' || c == '\n':
			fmt.Fprintf(&b, "\\%03o", c)
		case c < 0x20:
			b.WriteByte('^')
			b.WriteByte(c + '@')
		case c == 0x7f:
			b.WriteString("^?")
		default:
			b.WriteByte(c)
		}
		raw = raw[size:]
	}
	return b.String()
}

// processName keeps valid UTF-8 and escapes ASCII the way lsof does, so an
// ASCII name equals the former lsof command literal.
func processName(raw []byte) string {
	var b strings.Builder
	for len(raw) > 0 {
		r, size := utf8.DecodeRune(raw)
		c := raw[0]
		switch {
		case r == utf8.RuneError && size == 1:
			b.WriteRune(utf8.RuneError)
		case size > 1:
			b.Write(raw[:size])
		case c == '\\':
			b.WriteString(`\\`)
		case c == '\b':
			b.WriteString(`\b`)
		case c == '\f':
			b.WriteString(`\f`)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
			b.WriteString(`\r`)
		case c == '\t':
			b.WriteString(`\t`)
		case c < 0x20:
			b.WriteByte('^')
			b.WriteByte(c + '@')
		case c == 0x7f:
			b.WriteString(`\x7f`)
		default:
			b.WriteByte(c)
		}
		raw = raw[size:]
	}
	return b.String()
}

// cwdPath accepts an absolute, valid UTF-8 path without control characters.
// The bytes come from the kernel unescaped, so a backslash is literal.
func cwdPath(raw []byte) (string, bool) {
	if len(raw) == 0 || raw[0] != '/' || !utf8.Valid(raw) {
		return "", false
	}
	for _, c := range raw {
		if c < 0x20 || c == 0x7f {
			return "", false
		}
	}
	return string(raw), true
}
