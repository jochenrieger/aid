//go:build unix

package control

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/platform"
)

// SystemConfig returns the supervisor configuration of this host: native
// process identities, real probes and the DDEV admission observer on the
// verified local engine. It fails where socket peers and process identities
// cannot be verified; there is no unverified mode.
func SystemConfig(stateDir string, log func(string)) (Config, error) {
	peers, reason := platform.SystemPeerInspector()
	if peers == nil {
		return Config{}, errors.New("control-supervisor-unsupported: " + reason)
	}
	home, err := os.UserHomeDir()
	if err != nil || !cleanAbsolute(home) {
		return Config{}, errors.New("control-home-unavailable")
	}
	name := ""
	if current, err := user.Current(); err == nil {
		name = current.Username
	}
	uid := os.Getuid()
	// Without the service inspector no endpoint is attributed to a run; the
	// answer is then reported separately and never as the run's readiness.
	services, _ := platform.SystemServiceInspector()
	// The observer selects the engine in the children's controlled
	// environment, which has no host, context or configuration override.
	observer := adapters.NewControlObserver(adapters.ControlObserverConfig{Home: home, UID: uid, Peers: peers})
	config := Config{
		StateDir: stateDir, Peers: peers, Processes: systemProcesses{peers: peers, services: services, uid: uid}, Prober: systemProber{},
		DDEV: adaptedObserver{observer}, Resolver: systemResolver{}, Home: home, User: name, TempDir: os.TempDir(), Log: log,
		Path: capturedPath(os.Getenv("PATH")), Lang: capturedLocale(os.Getenv("LANG")),
	}
	// An anchored session is led by this same executable. Where its path
	// cannot be read, no declared command starts.
	executable, outcome := peers.Executable(os.Getpid())
	known := outcome == platform.Found && cleanAbsolute(string(executable))
	if known {
		config.Sessions = systemSessions{peers: peers, native: systemSessionNative(peers, services, uid), executable: string(executable)}
	}
	// The external control is the one dedicated native instance for explicit
	// Stops of command servers this supervisor did not start. Constructing it
	// reads nothing. Without it, or without the own executable to exclude,
	// no such server is ever stopped. AID's own processes and binaries are
	// never a target.
	if control, _ := platform.NewExternalControl(); control != nil && known {
		directory := filepath.Dir(string(executable))
		excluded := [][]byte{append([]byte{}, executable...)}
		for _, name := range []string{"aid-control", "dashboard", "verify-live"} {
			excluded = append(excluded, []byte(filepath.Join(directory, name)))
		}
		config.ExternalCommands = newExternalCommands(control, systemProber{}, int64(uid), []int{os.Getpid(), os.Getppid()}, excluded)
	}
	return config, nil
}

// capturedPath keeps the clean absolute directories of the supervisor's own
// executable search path, in order. It is the only search path a declared
// command gets; no project adds to it here.
func capturedPath(value string) string {
	parts := []string{}
	for _, part := range strings.Split(value, ":") {
		if cleaned := filepath.Clean(part); part != "" && filepath.IsAbs(part) && cleanAbsolute(cleaned) && len(parts) < 64 {
			parts = append(parts, cleaned)
		}
	}
	if joined := strings.Join(parts, ":"); joined != "" && len(joined) <= 4096 {
		return joined
	}
	return defaultPath
}

var localeName = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,64}$`)

func capturedLocale(value string) string {
	if localeName.MatchString(value) {
		return value
	}
	return defaultLang
}

// adaptedObserver narrows the adapters' observation to what the typed
// recipe uses.
type adaptedObserver struct{ observer *adapters.ControlObserver }

func (a adaptedObserver) Observe(ctx context.Context, name, root string) ddevObservation {
	return adaptObservation(a.observer.Observe(ctx, name, root))
}

func (a adaptedObserver) ObserveBatch(ctx context.Context, projects []adapters.ControlProject) []ddevObservation {
	seen := a.observer.ObserveBatch(ctx, projects)
	out := make([]ddevObservation, len(seen))
	for i, observation := range seen {
		out[i] = adaptObservation(observation)
	}
	return out
}

func adaptObservation(seen adapters.ControlObservation) ddevObservation {
	out := ddevObservation{Code: seen.Code, Registered: seen.Registered, Declared: seen.Declared, VersionVerified: seen.VersionVerified, LocalOnly: seen.LocalOnly, HelpersPresent: seen.HelpersPresent, Conflict: seen.Conflict,
		HooksAbsent: seen.HooksAbsent, Inputs: seen.InputDigest}
	if seen.Code == "" && seen.Binding.Verified() {
		out.Engine, out.DockerHost = seen.Binding.Fingerprint(), seen.Binding.DockerHost()
	}
	for _, item := range seen.Containers {
		out.Containers = append(out.Containers, ddevContainer{ID: item.ID, Service: item.Service, State: item.State, Health: item.Health, OneOff: item.OneOff})
	}
	return out
}

// systemResolver resolves a declared host name as the prober does: every
// address must be a loopback address.
type systemResolver struct{}

func (systemResolver) Loopback(ctx context.Context, host string) bool {
	_, local := systemProber{}.loopback(ctx, host)
	return local
}
