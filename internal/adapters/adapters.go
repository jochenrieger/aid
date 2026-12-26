// Package adapters owns source-specific parsers and read-only source registration.
package adapters

import (
	"context"
	"errors"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"regexp"
	"strings"
	"sync"
	"time"
)

type Config struct {
	Runner        collect.CommandRunner
	Identity      *model.Identity
	Host          model.Host
	TailscalePath string
	Resolve       func(string) (collect.Binary, error)
	Now           func() time.Time
	// DDEV configures the DDEV observer. Nil leaves the source disabled, so
	// nothing reads a registry or an engine by default.
	DDEV *DDEVConfig
	// TailscaleLocal lets the Tailscale source read the Serve configuration
	// from the application's local API. Nil keeps the command for every read,
	// as the verification reference does.
	TailscaleLocal *LocalServeConfig
}

const tailscaleVersionRetryCooldown = 5 * time.Minute

type tailscale struct {
	config            Config
	spec              collect.SourceSpec
	binary            collect.Binary
	hasBinary         bool
	mu                sync.Mutex
	version           *string
	versionDiagnostic string
	versionTried      bool
	versionTriedAt    time.Time
	versionInFlight   chan struct{}
	local             *localServe
}

const tailscaleBundledPath = "/Applications/Tailscale.app/Contents/MacOS/Tailscale"

func isTailscaleBundle(resolved string) bool {
	return withinBundle(resolved, "io.tailscale.ipn.macsys") || withinBundle(resolved, "io.tailscale.ipn.macos")
}

func Sources(c Config) []collect.Source {
	if c.Resolve == nil {
		c.Resolve = collect.ResolveBinary
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	spec := collect.SourceSpec{ID: "tailscale", Interval: 30 * time.Second, Timeout: 4 * time.Second, Coverage: "configured-serve-routes"}
	name := c.TailscalePath
	if name == "" {
		name = "tailscale"
	}
	b, err := c.Resolve(name)
	if err == nil && c.TailscalePath == tailscaleBundledPath && !isTailscaleBundle(b.ResolvedPath) {
		b, err = collect.Binary{}, errors.New("tailscale bundle identifier mismatch")
	}
	// Standalone macOS Tailscale (io.tailscale.ipn.macsys) bundles its CLI
	// inside /Applications/Tailscale.app when not symlinked onto PATH.
	if err != nil && c.TailscalePath == "" {
		if bundled, bErr := c.Resolve(tailscaleBundledPath); bErr == nil && isTailscaleBundle(bundled.ResolvedPath) {
			b, err = bundled, nil
		}
	}
	var local *localServe
	if c.TailscaleLocal != nil {
		local = newLocalServe(*c.TailscaleLocal)
	}
	var source collect.Source
	if err != nil && local == nil {
		spec.Disabled = model.Unavailable
		spec.Reason = "executable-unavailable"
		source = collect.Stub{Definition: spec}
	} else {
		reader := &tailscale{config: c, spec: spec, local: local}
		if err == nil {
			spec.ExecutablePath = model.Pointer(b.Path)
			spec.ResolvedExecutablePath = model.Pointer(b.ResolvedPath)
			reader.spec = spec
			reader.binary = b
			reader.hasBinary = true
		}
		source = reader
	}
	if c.DDEV == nil {
		return []collect.Source{source, collect.Stub{Definition: collect.SourceSpec{ID: "ddev", Interval: 30 * time.Second, Coverage: "not-collected", Disabled: model.Unsupported, Reason: "ddev-observer-not-configured"}}}
	}
	return []collect.Source{source, DDEVSource(*c.DDEV)}
}
func (s *tailscale) Spec() collect.SourceSpec { return s.spec }

var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9.-]+)?(?:\+[A-Za-z0-9.-]+)?$`)

func (s *tailscale) resolveVersion(ctx context.Context, at time.Time) (*string, string) {
	if ctx.Err() != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.version != nil {
			return s.version, ""
		}
		if s.versionTried {
			return nil, s.versionDiagnostic
		}
		return nil, "version-unavailable"
	}

	s.mu.Lock()
	for {
		if s.version != nil {
			version := s.version
			s.mu.Unlock()
			return version, ""
		}
		if s.versionInFlight != nil {
			wait := s.versionInFlight
			s.mu.Unlock()
			select {
			case <-wait:
			case <-ctx.Done():
				return nil, "version-unavailable"
			}
			s.mu.Lock()
			continue
		}
		if s.versionTried {
			elapsed := at.Sub(s.versionTriedAt)
			if elapsed >= 0 && elapsed < tailscaleVersionRetryCooldown {
				diag := s.versionDiagnostic
				s.mu.Unlock()
				return nil, diag
			}
		}
		done := make(chan struct{})
		s.versionInFlight = done
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			if s.versionInFlight == done {
				s.versionInFlight = nil
			}
			s.mu.Unlock()
			close(done)
		}()
		break
	}

	r := s.config.Runner.Run(ctx, collect.Command{Binary: s.binary, Args: []string{"version"}, Timeout: s.spec.Timeout})
	if ctx.Err() != nil {
		// Caller cancellation must not poison or start the retry cooldown.
		return nil, "version-unavailable"
	}
	var version *string
	var diag string
	if r.ExitCode == 0 && r.Code == "" {
		lines := strings.Split(string(r.Stdout), "\n")
		if len(lines) > 0 && versionPattern.MatchString(strings.TrimSpace(lines[0])) {
			version = model.Pointer(strings.TrimSpace(lines[0]))
		} else {
			diag = "version-unrecognized"
		}
	} else {
		diag = "version-unavailable"
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.version != nil {
		return s.version, ""
	}
	s.versionTried = true
	s.versionTriedAt = at
	if version != nil {
		s.version = version
		s.versionDiagnostic = ""
		return s.version, ""
	}
	s.versionDiagnostic = diag
	return nil, diag
}

func (s *tailscale) Collect(ctx context.Context) collect.Result {
	at := s.config.Now().UTC()
	var metadata *collect.SourceMetadata
	var versionDiag string
	if s.hasBinary {
		var version *string
		version, versionDiag = s.resolveVersion(ctx, at)
		metadata = &collect.SourceMetadata{Version: version, ExecutablePath: &s.binary.Path, ResolvedExecutablePath: &s.binary.ResolvedPath}
	}
	finish := func(out collect.Result, notes ...model.Diagnostic) collect.Result {
		out.Metadata = metadata
		if versionDiag != "" {
			out.Diagnostics = append(out.Diagnostics, diagnostic(versionDiag))
		}
		out.Diagnostics = append(out.Diagnostics, notes...)
		return out
	}
	notes := []model.Diagnostic{}
	if s.local != nil {
		body, code := s.local.read(ctx)
		if code == "" {
			return finish(ParseServe(collect.CommandResult{ExitCode: 0, Stdout: body}, s.config.Identity, at), model.Diagnostic{Code: "serve-read-local-api", Message: "The Serve configuration was read from the Tailscale local API."})
		}
		if !s.hasBinary {
			if code == localAbsent {
				return finish(failed("executable-unavailable", at))
			}
			return finish(failed(code, at))
		}
		// The command reads the same configuration; say why it was needed.
		notes = append(notes, model.Diagnostic{Code: "serve-read-command", Message: "The Serve configuration was read by running the tailscale command."})
		if code != localAbsent {
			notes = append(notes, model.Diagnostic{Code: code, Message: "The Tailscale local API gave no usable answer."})
		}
	}
	r := s.config.Runner.Run(ctx, collect.Command{Binary: s.binary, Args: []string{"serve", "status", "--json"}, Timeout: s.spec.Timeout})
	return finish(ParseServe(r, s.config.Identity, at), notes...)
}
func diagnostic(code string) model.Diagnostic {
	return model.Diagnostic{Code: code, Message: "Source metadata or configuration coverage is limited."}
}
func failed(code string, at time.Time) collect.Result {
	return collect.Result{Availability: model.Unavailable, ObservedAt: at, Diagnostics: []model.Diagnostic{diagnostic(code)}}
}
func failureCode(r collect.CommandResult) string {
	if r.Code != "" {
		return r.Code
	}
	return "command-exit"
}
