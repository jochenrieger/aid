//go:build darwin && cgo

package platform

import (
	"context"
	"os"
	"sort"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/model"
)

// timedInspector accumulates call counts, outcomes and durations per read.
type timedInspector struct {
	Inspector
	calls    map[string]int
	spent    map[string]time.Duration
	outcomes map[string]int
}

func (t *timedInspector) note(call string, started time.Time, outcome Outcome) {
	t.calls[call]++
	t.spent[call] += time.Since(started)
	t.outcomes[call+"/"+[]string{"found", "gone", "denied", "limit", "failed", "incompatible"}[outcome]]++
}
func (t *timedInspector) Processes() ([]RawProcess, Outcome) {
	started := time.Now()
	rows, outcome := t.Inspector.Processes()
	t.note("processes", started, outcome)
	return rows, outcome
}
func (t *timedInspector) Label(pid int) ([]byte, Outcome) {
	started := time.Now()
	label, outcome := t.Inspector.Label(pid)
	t.note("label", started, outcome)
	return label, outcome
}
func (t *timedInspector) Listeners(pid int) ([]RawListener, Outcome) {
	started := time.Now()
	rows, outcome := t.Inspector.Listeners(pid)
	t.note("listeners", started, outcome)
	return rows, outcome
}
func (t *timedInspector) Identity(pid int) (RawIdentity, Outcome) {
	started := time.Now()
	identity, outcome := t.Inspector.Identity(pid)
	t.note("identity", started, outcome)
	return identity, outcome
}
func (t *timedInspector) CWD(pid int) ([]byte, Outcome) {
	started := time.Now()
	cwd, outcome := t.Inspector.CWD(pid)
	t.note("cwd", started, outcome)
	return cwd, outcome
}
func (t *timedInspector) Executable(pid int) ([]byte, Outcome) {
	started := time.Now()
	path, outcome := t.Inspector.Executable(pid)
	t.note("executable", started, outcome)
	return path, outcome
}

func selfCPU() time.Duration {
	var usage syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	return time.Duration(usage.Utime.Sec+usage.Stime.Sec)*time.Second + time.Duration(usage.Utime.Usec+usage.Stime.Usec)*time.Microsecond
}

// Opt-in host scan: AID_LIVE_COST=<scans>. It prints counts, outcome
// categories and timings only; no label, name, path, address or port.
func TestLiveNativeScanCost(t *testing.T) {
	scans, err := strconv.Atoi(os.Getenv("AID_LIVE_COST"))
	if err != nil || scans < 1 || scans > 100 {
		t.Skip("set AID_LIVE_COST to a scan count between 1 and 100")
	}
	bridge, reason := newInspector()
	if bridge == nil {
		t.Fatal(reason)
	}
	// The process table holds this process with the identity libproc reports.
	table, outcome := bridge.Processes()
	self, _ := bridge.Identity(os.Getpid())
	found := false
	for _, row := range table {
		if row.PID == os.Getpid() {
			found = row.UID == int64(os.Getuid()) && row.PPID == os.Getppid() && row.Start.Equal(self.Start) && !row.Start.IsZero()
		}
	}
	if outcome != Found || !found {
		t.Fatal("own process table row missing or different", outcome)
	}
	// PID 1 belongs to another user: the kernel refuses its descriptors and
	// working directory and has no readable argument area for this caller.
	if os.Getuid() != 0 {
		if _, outcome := bridge.Listeners(1); outcome != Denied {
			t.Fatal(outcome)
		}
		if _, outcome := bridge.CWD(1); outcome != Denied {
			t.Fatal(outcome)
		}
		if _, outcome := bridge.Label(1); outcome != Gone {
			t.Fatal(outcome)
		}
	}
	timed := &timedInspector{Inspector: bridge, calls: map[string]int{}, spent: map[string]time.Duration{}, outcomes: map[string]int{}}
	source := NativeSource(Config{Inspector: timed, Identity: model.NewIdentity("live-cost", [32]byte{1}), Host: model.Host{ID: "live-cost"}})
	var wall, cpu time.Duration
	for i := 0; i < scans; i++ {
		before, started := selfCPU(), time.Now()
		out := source.Collect(context.Background())
		elapsed, used := time.Since(started), selfCPU()-before
		wall, cpu = wall+elapsed, cpu+used
		confirmed, withCWD, withExecutable, overNameBound := 0, 0, 0, 0
		for _, l := range out.Listeners {
			if l.ProcessID != nil {
				confirmed++
			}
		}
		// Reason codes of a missing executable path, counted per code. The
		// 512 bytes are the bound a saved name can key (plan 021).
		reasons := map[string]int{}
		for _, p := range out.Processes {
			if p.CWD != nil {
				withCWD++
			}
			if p.ExecutablePath != nil {
				withExecutable++
				if len(*p.ExecutablePath) > 512 {
					overNameBound++
				}
			} else if p.ExecutablePathReason != nil && *p.ExecutablePathReason != "not-selected" {
				reasons[*p.ExecutablePathReason]++
			}
		}
		codes := []string{}
		for _, d := range out.Diagnostics {
			codes = append(codes, d.Code)
		}
		t.Logf("scan %d: availability=%s complete=%v processes=%d listeners=%d confirmed=%d cwd=%d executable=%d executable-over-512-bytes=%d executable-missing=%v diagnostics=%v wall=%s cpu=%s", i+1, out.Availability, out.Complete, len(out.Processes), len(out.Listeners), confirmed, withCWD, withExecutable, overNameBound, reasons, codes, elapsed.Round(10*time.Microsecond), used.Round(10*time.Microsecond))
		if i+1 < scans {
			time.Sleep(time.Second)
		}
	}
	names := []string{}
	for name := range timed.calls {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		t.Logf("%-9s calls/scan=%d mean=%s total/scan=%s", name, timed.calls[name]/scans, (timed.spent[name] / time.Duration(timed.calls[name])).Round(10*time.Nanosecond), (timed.spent[name] / time.Duration(scans)).Round(10*time.Microsecond))
	}
	outcomes := []string{}
	for name := range timed.outcomes {
		outcomes = append(outcomes, name)
	}
	sort.Strings(outcomes)
	for _, name := range outcomes {
		t.Logf("outcome %-18s per scan=%.1f", name, float64(timed.outcomes[name])/float64(scans))
	}
	t.Logf("mean per scan: wall=%s cpu=%s; at a five-second cadence %.3f%% of one core", (wall / time.Duration(scans)).Round(10*time.Microsecond), (cpu / time.Duration(scans)).Round(10*time.Microsecond), float64(cpu)/float64(scans)/float64(5*time.Second)*100)
}
