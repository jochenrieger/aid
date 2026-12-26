// Package verify implements explicitly opted-in, local read-only verification.
// Reports contain no observations, tokens, private labels, paths or CLI output.
package verify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"sync"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
)

type Config struct {
	Live           bool
	Trial          bool
	StateDirectory string
	SummaryFile    string
	TailscalePath  string
	Workload       string
	// DDEVReference names a file holding the output of ddev list
	// --json-output that the user ran. The helper never runs that command.
	DDEVReference string
	// History turns retained history on in the helper's throwaway state
	// directory, for the paired cost trial of the same build and sources. The
	// helper runs with history off unless it is set.
	History bool
}

// Report is the summary. RetainedHistory is the setting the application was
// started with, not evidence that the ledger recorded.
type Report struct {
	SchemaVersion     string        `json:"schemaVersion"`
	StartedAt         time.Time     `json:"startedAt"`
	FinishedAt        time.Time     `json:"finishedAt"`
	OS                string        `json:"os"`
	Architecture      string        `json:"architecture"`
	Compiler          string        `json:"compiler"`
	Workload          string        `json:"workload"`
	RetainedHistory   bool          `json:"retainedHistory"`
	Verdict           string        `json:"verdict"`
	FailureCode       string        `json:"failureCode,omitempty"`
	Startup           Startup       `json:"startup"`
	Sources           []SourceCheck `json:"sources"`
	DDEV              DDEVCheck     `json:"ddev"`
	Listener          ListenerCheck `json:"listener"`
	Trial             *Trial        `json:"trial"`
	ReferenceCommands CommandCost   `json:"referenceCommands"`
	Cleanup           Cleanup       `json:"cleanup"`
	Limitations       []string      `json:"limitations"`
}
type Startup struct {
	HealthMillis        int64 `json:"healthMillis"`
	ShellMillis         int64 `json:"shellMillis"`
	InitializingSources int   `json:"initializingSources"`
	Passed              bool  `json:"passed"`
}
type Cleanup struct {
	ApplicationStopped bool `json:"applicationStopped"`
	StateRemoved       bool `json:"stateRemoved"`
	ListenerClosed     bool `json:"listenerClosed"`
}
type Mismatch struct {
	Entity   string   `json:"entity"`
	ID       string   `json:"id,omitempty"`
	Category string   `json:"category"`
	Fields   []string `json:"fields"`
	Family   string   `json:"family,omitempty"`
	Port     int      `json:"port,omitempty"`
}
type SourceCheck struct {
	SourceID                  string        `json:"sourceId"`
	Implementation            string        `json:"implementation,omitempty"`
	Availability              string        `json:"availability"`
	Freshness                 string        `json:"freshness"`
	Complete                  bool          `json:"complete"`
	ReferenceAvailability     string        `json:"referenceAvailability"`
	ReferenceComplete         bool          `json:"referenceComplete"`
	Generation                uint64        `json:"generation"`
	ObservationDeltaMillis    *int64        `json:"observationDeltaMillis"`
	CachedRecords             int           `json:"cachedRecords"`
	ReferenceRecords          int           `json:"referenceRecords"`
	MatchedRecords            int           `json:"matchedRecords"`
	Attempts                  int           `json:"attempts"`
	ReconciledChanges         int           `json:"reconciledChanges"`
	MismatchCount             int           `json:"mismatchCount"`
	Mismatches                []Mismatch    `json:"mismatches"`
	Equivalences              []Equivalence `json:"equivalences"`
	Verified                  bool          `json:"verified"`
	IntervalPlusLastRunMillis int64         `json:"intervalPlusLastRunMillis"`
	PublicationDelayMillis    *int64        `json:"publicationDelayMillis"`
}

// Equivalence counts fields that matched only after an exact re-encoding rule.
type Equivalence struct {
	Rule   string `json:"rule"`
	Fields int    `json:"fields"`
}
type ListenerCheck struct {
	Family            string     `json:"family"`
	Port              int        `json:"port"`
	BoundAt           *time.Time `json:"boundAt"`
	FirstAddedAt      *time.Time `json:"firstAddedAt"`
	ClosedAt          *time.Time `json:"closedAt"`
	FirstRemovedAt    *time.Time `json:"firstRemovedAt"`
	AddedGeneration   uint64     `json:"addedGeneration"`
	RemovedGeneration uint64     `json:"removedGeneration"`
	AddMillis         int64      `json:"addMillis"`
	RemoveMillis      int64      `json:"removeMillis"`
	Passed            bool       `json:"passed"`
}
type CommandCost struct {
	Spawns                uint64  `json:"spawns"`
	Failures              uint64  `json:"failures"`
	DurationMillis        int64   `json:"durationMillis"`
	UserCPUMillis         float64 `json:"userCpuMillis"`
	SystemCPUMillis       float64 `json:"systemCpuMillis"`
	MaxIndividualChildRSS int64   `json:"maxIndividualChildRss"`
	RSSUnit               string  `json:"rssUnit"`
}

func commandCost(after, before collect.RunnerMetrics) CommandCost {
	return CommandCost{Spawns: after.SpawnCount - before.SpawnCount, Failures: after.Failures - before.Failures, DurationMillis: (after.Duration - before.Duration).Milliseconds(), UserCPUMillis: float64(after.UserCPU-before.UserCPU) / float64(time.Millisecond), SystemCPUMillis: float64(after.SystemCPU-before.SystemCPU) / float64(time.Millisecond), MaxIndividualChildRSS: after.MaxChildPeakRSS, RSSUnit: safeRSSUnit(after.PeakRSSUnit)}
}
func safeRSSUnit(value string) string {
	if value == "bytes" {
		return value
	}
	return "unavailable"
}

type failure string

func (f failure) Error() string { return string(f) }
func SafeError(err error) string {
	var f failure
	if errors.As(err, &f) {
		return string(f)
	}
	if errors.Is(err, context.Canceled) {
		return "verification-canceled"
	}
	return "verification-failed"
}

type progress struct {
	mu     sync.Mutex
	writer io.Writer
}

func (p *progress) emit(phase string, elapsed time.Duration, requests, failures uint64) {
	if p.writer == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	json.NewEncoder(p.writer).Encode(struct {
		Event         string `json:"event"`
		Phase         string `json:"phase"`
		ElapsedMillis int64  `json:"elapsedMillis"`
		Requests      uint64 `json:"requests"`
		Failures      uint64 `json:"failures"`
	}{"progress", phase, elapsed.Milliseconds(), requests, failures})
}
func baseReport(workload string) Report {
	return Report{SchemaVersion: "aid-verification/1", StartedAt: time.Now().UTC(), OS: runtime.GOOS, Architecture: runtime.GOARCH, Compiler: runtime.Version(), Workload: workload, Verdict: "live-coverage-unverified", Sources: []SourceCheck{}, DDEV: DDEVCheck{States: map[string]int{}, Attended: AttendedCheck{Mismatches: map[string]int{}, StatedDifferences: map[string]int{}}}, Limitations: []string{
		"DDEV states are derived from DDEV's project registry and the local engine's container list by the reviewed rules of DDEV 1.25.4, 1.25.5 and 1.25.6; unavailable engines remain unknown, global overrides are refused, and URLs are not derived. The helper's second reading shares the engine transport with the product and applies the rules in separate code, so agreement shows consistency with the inputs, not agreement with ddev list.",
		"Agreement with ddev list is shown only by the attended comparison, on a file the user produced by running ddev list --json-output. The helper, the product and the tests never run a DDEV or Docker command. A state with count zero under ddev.states was not observed live.",
		"Native observations from the system interface are compared with an independent ps/lsof command reference. The product reads Tailscale's Serve configuration from the application's local API where that application is recognised; the reference runs the tailscale command. Both use the same parser; synthetic fixtures provide its separately expected behavior.",
		"Labels and names that the command reference prints with escapes match through exact re-encoding rules. A working directory the reference discarded as escaped is accepted without comparison when the product path needs such an escape. Fields matched either way are counted per rule as equivalences.",
		"Current-user observable scope only; listener presence is not application health or reachability.",
		"The command reference reports process start to the second; the product's microsecond start is compared after truncation, so a PID that restarted within one second is indistinguishable to the comparison. Boot namespace is compared by presence/confidence, not by opaque ID equality across installations.",
		"Actual sleep/wake, daemon-side CPU, OS energy and wakeup counts are unmeasured.",
		"Native collection runs inside the parent process, so its cost is parent CPU. Parent CPU also includes same-process verification orchestration and load clients. RSS-sampling child cost is reported separately.",
		"Child peak RSS is the lifetime maximum individual waited-child figure, not a sum or a concurrent group peak. Concurrent child peak footprint is unavailable.",
		"Interval plus last run duration is a derived collection bound. Publication delay is unavailable separately; owned listener timings include collection and publication.",
		"Waited-child CPU is attributed when a command finishes; a command crossing a phase boundary can shift CPU between phases.",
		"Reference command failure counts include routine nonzero exits, such as lsof exit 1 for empty or partial selections; source failure counts mean non-ok collection results.",
		"Parent RSS includes helper memory. Agreed unknown-start identities remain conservative identity-unknown mismatches without a separate counter.",
		"The frozen scheduler polls every 200 ms and re-arms from poll time; ordinary tick jitter makes the effective native period 5.0 to 5.2 seconds.",
	}}
}
