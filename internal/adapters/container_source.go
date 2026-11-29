package adapters

import (
	"context"
	"strconv"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

// ContainerConfig supplies the identity and local transport dependencies. This
// source owns its Engine, reads no DDEV registry and never runs a command.
type ContainerConfig struct {
	Identity          *model.Identity
	Home              string
	Getenv            func(string) string
	UID               int
	Peers             platform.PeerInspector
	PeersReason       string
	Products          []EngineProduct
	DefaultSocket     string
	RuntimePreference func() string
	EngineBudget      time.Duration
	PublishReserve    time.Duration
	Now               func() time.Time
}

const ContainersCoverage = "local-engine-container-inventory; source-reported-state-and-health; published-ports-not-tested"

type containersSource struct {
	config ContainerConfig
	spec   collect.SourceSpec
	engine *Engine
	// gate serializes observations while remaining cancellation-aware when
	// another caller is blocked in engine I/O.
	gate chan struct{}
	// Only fixed-length opaque fingerprints survive between observations.
	selection, socket, listener string
}

func ContainersSource(c ContainerConfig) collect.Source {
	spec := collect.SourceSpec{ID: "containers", Interval: 30 * time.Second, Timeout: 4 * time.Second, Coverage: ContainersCoverage}
	if c.Peers == nil || c.Identity == nil || c.Home == "" {
		spec.Disabled, spec.Reason = model.Unavailable, "containers-observer-not-configured"
		if c.Peers == nil {
			spec.Reason = "containers-peer-inspector-unavailable"
		}
		if c.PeersReason == platform.UnsupportedPlatform {
			spec.Disabled, spec.Reason = model.Unsupported, "containers-platform-unsupported"
		}
		return collect.Stub{Definition: spec}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.EngineBudget <= 0 {
		c.EngineBudget = 3 * time.Second
	}
	if c.PublishReserve <= 0 {
		c.PublishReserve = 500 * time.Millisecond
	}
	return &containersSource{
		config: c,
		spec:   spec,
		engine: NewEngine(EngineConfig{Home: c.Home, Getenv: c.Getenv, UID: c.UID, Peers: c.Peers, Products: c.Products, DefaultSocket: c.DefaultSocket, RuntimePreference: c.RuntimePreference}),
		gate:   make(chan struct{}, 1),
	}
}

func (s *containersSource) Spec() collect.SourceSpec { return s.spec }

func selectionTuple(e endpoint) []string {
	return []string{e.rule, e.context, e.path, e.product.Name, e.product.Socket, e.product.BundleID}
}

func (s *containersSource) Collect(ctx context.Context) collect.Result {
	if ctx.Err() != nil {
		return collect.Result{Availability: model.Unavailable, ObservedAt: s.config.Now().UTC(), Diagnostics: []model.Diagnostic{note("engine-deadline", "The local engine supplied no usable container inventory. Retained observations, if any, are dated.")}}
	}
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return collect.Result{Availability: model.Unavailable, ObservedAt: s.config.Now().UTC(), Diagnostics: []model.Diagnostic{note("engine-deadline", "The local engine supplied no usable container inventory. Retained observations, if any, are dated.")}}
	}
	at := s.config.Now().UTC()
	plan := s.engine.Plan()
	discard := false
	nextSelection, nextSocket, nextListener := s.selection, s.socket, s.listener
	// Absent sockets retain their recognised selection tuple but have zero file
	// identity. Unknown selection cannot establish either continuity or a change.
	if plan.endpoint.path != "" {
		selection := s.config.Identity.ID("container-selection", selectionTuple(plan.endpoint)...)
		if nextSelection != "" && nextSelection != selection {
			discard = true
			nextSocket, nextListener = "", ""
		}
		nextSelection = selection
		if plan.endpoint.inode != 0 {
			socket := s.config.Identity.ID("container-socket", selection, strconv.FormatUint(plan.endpoint.device, 10), strconv.FormatUint(plan.endpoint.inode, 10))
			if nextSocket != "" && nextSocket != socket {
				discard, nextListener = true, ""
			}
			nextSocket = socket
		}
	}
	// Setup and selection consume the same source deadline as the read.
	budget, release := engineBudgetContext(ctx, s.config.EngineBudget, s.config.PublishReserve)
	engine := s.engine.FetchContainers(budget, plan)
	release()
	if engine.verifiedIdentity != nil {
		who := engine.verifiedIdentity
		parts := append(selectionTuple(who.endpoint), strconv.FormatUint(who.device, 10), strconv.FormatUint(who.inode, 10), strconv.Itoa(who.pid), strconv.FormatInt(who.start, 10), strconv.Itoa(s.config.UID))
		listener := s.config.Identity.ID("container-engine", parts...)
		if nextListener != "" && nextListener != listener {
			discard = true
		}
		nextListener = listener
	}
	if engine.Code == "engine-socket-changed" || engine.Code == "engine-listener-changed" {
		// A racing endpoint cannot establish that retained inventory still applies.
		discard = true
	}
	if ctx.Err() == nil {
		// Commit continuity state only when this collection was not cancelled
		// mid-flight (for example by a concurrent runtime switch).
		s.selection, s.socket, s.listener = nextSelection, nextSocket, nextListener
	}
	if engine.Scope == EngineOutOfScope {
		if ctx.Err() == nil {
			s.selection, s.socket, s.listener = "", "", ""
		}
		return collect.Result{Availability: model.OutOfScope, ObservedAt: at, DiscardPrevious: discard, Diagnostics: []model.Diagnostic{note(engine.Code, "The selected endpoint is not a verified local engine; no inventory was accepted.")}}
	}
	if engine.Scope != EngineLocal || engine.Code != "" || engine.verifiedIdentity == nil {
		code := engine.Code
		if code == "" {
			code = "containers-engine-unavailable"
		}
		return collect.Result{Availability: model.Unavailable, ObservedAt: at, DiscardPrevious: discard, Diagnostics: []model.Diagnostic{note(code, "The local engine supplied no usable container inventory. Retained observations, if any, are dated.")}}
	}
	out := ParseContainers(engine.Containers, s.config.Identity, nextListener, at)
	out.DiscardPrevious = discard
	return out
}
