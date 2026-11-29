// Package platform supplies bounded native observation sources.
package platform

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
)

type Config struct {
	Runner   collect.CommandRunner
	Identity *model.Identity
	Host     model.Host
	// Injection points never scan the host in parser/unit tests.
	Resolve    func(string) (collect.Binary, error)
	BootReader func() (string, error)
	UID        *int64
	Now        func() time.Time
	Platform   string
	// Inspector supplies the raw facts of NativeSource.
	Inspector Inspector
}

func Supported() bool { return runtime.GOOS == "darwin" }

func (c *Config) platform() string {
	if c.Platform != "" {
		return c.Platform
	}
	return runtime.GOOS
}
func (c *Config) defaults() {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.BootReader == nil {
		c.BootReader = readBootID
	}
}
func (c *Config) uid() int64 {
	if c.UID != nil {
		return *c.UID
	}
	return int64(os.Getuid())
}

// NativeSource observes processes and TCP listeners through c.Inspector,
// without subprocesses. Without an inspector the source is explicitly
// unavailable; it never scans by default and never falls back to
// CommandSource. The dashboard passes SystemInspector.
func NativeSource(c Config) collect.Source {
	spec := collect.SourceSpec{ID: "native", Interval: 5 * time.Second, Timeout: 4 * time.Second, Coverage: "current-user-observable"}
	reason := ""
	if c.Inspector == nil {
		reason = "native-inspector-missing"
	} else if absent, ok := c.Inspector.(missing); ok {
		reason = absent.reason
	}
	// A system without an inspector is unsupported; a supported system whose
	// build lacks the inspector is unavailable.
	if reason == unsupportedPlatform {
		spec.Disabled = model.Unsupported
		spec.Reason = reason
		return collect.Stub{Definition: spec}
	}
	if reason != "" {
		spec.Disabled = model.Unavailable
		spec.Reason = reason
		return collect.Stub{Definition: spec}
	}
	c.defaults()
	spec.Version = model.Pointer(c.Inspector.Backend())
	return &system{config: c, spec: spec, uid: c.uid(), bootState: bootState{reader: c.BootReader, identity: c.Identity}}
}

// SystemInspector returns this build's operating system interface. A build
// without one returns a placeholder that makes NativeSource unavailable with
// the reason.
func SystemInspector() Inspector {
	inspector, reason := newInspector()
	if inspector == nil {
		return missing{reason: reason}
	}
	return inspector
}

type missing struct{ reason string }

const unsupportedPlatform = "unsupported-platform"

func (missing) Backend() string                        { return "" }
func (missing) Processes() ([]RawProcess, Outcome)     { return nil, Failed }
func (missing) Label(int) ([]byte, Outcome)            { return nil, Failed }
func (missing) Listeners(int) ([]RawListener, Outcome) { return nil, Failed }
func (missing) Identity(int) (RawIdentity, Outcome)    { return RawIdentity{}, Failed }
func (missing) CWD(int) ([]byte, Outcome)              { return nil, Failed }
func (missing) Executable(int) ([]byte, Outcome)       { return nil, Failed }

// bootState reads the boot identity once per source. Without it the source
// uses a random namespace and no process identity is authoritative.
type bootState struct {
	reader                func() (string, error)
	identity              *model.Identity
	once                  sync.Once
	boot                  *string
	namespace, bootReason string
}

func (s *bootState) initializeBoot() {
	s.once.Do(func() {
		var random [32]byte
		if _, err := rand.Read(random[:]); err != nil {
			panic("native identity randomness unavailable")
		}
		s.namespace = hex.EncodeToString(random[:])
		raw, err := s.reader()
		if err != nil {
			s.bootReason = "boot-identity-unavailable"
			return
		}
		normalized, ok := normalizeBoot(raw)
		if !ok {
			s.bootReason = "boot-identity-invalid"
			return
		}
		opaque := s.identity.ID("boot", normalized)
		s.boot = &opaque
		s.namespace = opaque
	})
}
func normalizeBoot(v string) (string, bool) {
	if len(v) != 36 {
		return "", false
	}
	nonzero := false
	for i, c := range v {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return "", false
			}
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return "", false
		}
		if c != '0' {
			nonzero = true
		}
	}
	return strings.ToLower(v), nonzero
}
