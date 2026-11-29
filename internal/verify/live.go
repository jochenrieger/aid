package verify

import (
	"context"
	"crypto/rand"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/api"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

type application interface {
	run(context.Context) error
	close()
	endpoint() string
	tokenFile() string
	metrics() api.Metrics
	initial() model.Snapshot
}
type appRuntime struct{ app *api.Application }

func (a appRuntime) run(ctx context.Context) error { return a.app.Run(ctx) }
func (a appRuntime) close()                        { a.app.Close() }
func (a appRuntime) endpoint() string              { return a.app.URL }
func (a appRuntime) tokenFile() string             { return a.app.TokenFile }
func (a appRuntime) metrics() api.Metrics          { return a.app.Metrics() }
func (a appRuntime) initial() model.Snapshot       { return a.app.Store.Snapshot() }

type references interface {
	read(context.Context, string) collect.Result
	gone(context.Context, []difference) (map[string]bool, error)
	metrics() collect.RunnerMetrics
}
type sourceReferences struct {
	sources map[string]collect.Source
	runner  *collect.Runner
	ps      collect.Binary
}

func newReferences(host model.Host, tailscalePath string) (references, error) {
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return nil, failure("reference-randomness-unavailable")
	}
	identity := model.NewIdentity(host.ID, key)
	runner := collect.NewRunner()
	sources := map[string]collect.Source{"native": platform.CommandSource(platform.Config{Runner: runner, Identity: identity, Host: host})}
	for _, source := range adapters.Sources(adapters.Config{Runner: runner, Identity: identity, Host: host, TailscalePath: tailscalePath}) {
		// The product's DDEV source is never used as its own reference.
		if source.Spec().ID == "tailscale" {
			sources["tailscale"] = source
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		sources["ddev"] = newDDEVReference(home)
	}
	ps, err := collect.ResolveBinary("/bin/ps")
	if err != nil {
		return nil, failure("reference-ps-unavailable")
	}
	return &sourceReferences{sources: sources, runner: runner, ps: ps}, nil
}
func (r *sourceReferences) metrics() collect.RunnerMetrics { return r.runner.Metrics() }
func (r *sourceReferences) read(ctx context.Context, id string) collect.Result {
	source, exists := r.sources[id]
	if !exists {
		return collect.Result{Availability: model.Unavailable}
	}
	spec := source.Spec()
	if spec.Disabled == model.Unsupported || spec.Disabled == model.OutOfScope {
		return collect.Result{Availability: spec.Disabled}
	}
	operation, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	result := source.Collect(operation)
	if operation.Err() != nil {
		return collect.Result{Availability: model.Unavailable}
	}
	return result
}

var psIdentityRow = regexp.MustCompile(`^\s*([0-9]+)\s+([0-9]+)\s+(-?[0-9]+)\s+(.{24})(?:\s+(.*))?$`)

// This independent, identity-only verifier parser never retains or interprets
// the trailing command label. Fixtures establish exact signed-UID/UTC behavior.
func parseIdentitySample(stdout []byte) (map[string]bool, error) {
	identities := map[string]bool{}
	for _, line := range strings.Split(string(stdout), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		match := psIdentityRow.FindStringSubmatch(line)
		if match == nil {
			return nil, failure("identity-probe-schema")
		}
		pid, err := strconv.Atoi(match[1])
		if err != nil || pid <= 0 {
			return nil, failure("identity-probe-schema")
		}
		if _, err = strconv.Atoi(match[2]); err != nil {
			return nil, failure("identity-probe-schema")
		}
		_, err = strconv.ParseInt(match[3], 10, 64)
		if err != nil {
			return nil, failure("identity-probe-schema")
		}
		started, err := time.ParseInLocation(time.ANSIC, match[4], time.UTC)
		if err != nil {
			return nil, failure("identity-probe-schema")
		}
		// Retain every UID: a scope leak must not be mistaken for a dead process.
		identities[processKey(model.Process{PID: pid, StartTime: &started})] = true
	}
	return identities, nil
}
func (r *sourceReferences) gone(ctx context.Context, differences []difference) (map[string]bool, error) {
	needed := false
	for _, diff := range differences {
		if diff.process != nil && diff.process.StartTime != nil && (diff.report.Category == "cached-only" || diff.report.Category == "reference-only") {
			needed = true
		}
	}
	if !needed {
		return map[string]bool{}, nil
	}
	result := r.runner.Run(ctx, collect.Command{Binary: r.ps, Args: []string{"-axo", "pid=,ppid=,uid=,lstart=,comm="}, Timeout: 4 * time.Second})
	if result.Code != "" || result.ExitCode != 0 || len(result.Stderr) > 0 {
		return nil, failure("identity-probe-unavailable")
	}
	alive, err := parseIdentitySample(result.Stdout)
	if err != nil {
		return nil, err
	}
	gone := map[string]bool{}
	for _, diff := range differences {
		if diff.process != nil && diff.process.StartTime != nil && (diff.report.Category == "cached-only" || diff.report.Category == "reference-only") && !alive[processKey(*diff.process)] {
			gone[diff.key] = true
		}
	}
	return gone, nil
}

type rssSampler interface {
	sample(context.Context) (*int64, error)
	metrics() collect.RunnerMetrics
}
type ownRSS struct {
	runner *collect.Runner
	ps     collect.Binary
}

func newRSS() (rssSampler, error) {
	binary, err := collect.ResolveBinary("/bin/ps")
	if err != nil {
		return nil, failure("rss-tool-unavailable")
	}
	return &ownRSS{runner: collect.NewRunner(), ps: binary}, nil
}
func (s *ownRSS) metrics() collect.RunnerMetrics { return s.runner.Metrics() }
func parseRSS(stdout []byte) (*int64, error) {
	fields := strings.Fields(string(stdout))
	if len(fields) != 1 {
		return nil, failure("rss-schema")
	}
	kib, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || kib <= 0 || kib > math.MaxInt64/1024 {
		return nil, failure("rss-schema")
	}
	bytes := kib * 1024
	return &bytes, nil
}
func (s *ownRSS) sample(ctx context.Context) (*int64, error) {
	result := s.runner.Run(ctx, collect.Command{Binary: s.ps, Args: []string{"-p", strconv.Itoa(os.Getpid()), "-o", "rss="}, Timeout: 4 * time.Second})
	if result.Code != "" || result.ExitCode != 0 || len(result.Stderr) > 0 {
		return nil, failure("rss-unavailable")
	}
	return parseRSS(result.Stdout)
}
