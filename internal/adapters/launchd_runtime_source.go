package adapters

import (
	"context"
	"sort"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

const LaunchdRuntimeCoverage = "selected-definition-labels; collector-caller-context-only; no-loaded-file-ownership-or-health"
const LaunchdDisabledCoverage = "selected-definition-labels; current-uid-gui-disable-overrides-only; effective-enablement-unknown"
const launchdSelectedLimit = 2048

type LaunchdRuntimeConfig struct {
	Inspector         platform.LaunchdRuntimeInspector
	Identity          *model.Identity
	CollectorInstance string
	Selection         func(context.Context, string) collect.DefinitionSelection
	Now               func() time.Time
}

type selectedLaunchdFact struct {
	runtime  *model.LaunchdRuntime
	disabled *model.LaunchdDisabled
}
type launchdRuntimeSource struct {
	config         LaunchdRuntimeConfig
	spec           collect.SourceSpec
	kind           platform.LaunchdRead
	context        string
	busy           sync.Mutex
	uid            int64
	selectionScope string
	cache          map[string]selectedLaunchdFact
}

func LaunchdRuntimeSource(c LaunchdRuntimeConfig) collect.Source {
	return newLaunchdRuntimeSource(c, platform.LaunchdList)
}
func LaunchdDisabledSource(c LaunchdRuntimeConfig) collect.Source {
	return newLaunchdRuntimeSource(c, platform.LaunchdDisabled)
}
func newLaunchdRuntimeSource(c LaunchdRuntimeConfig, kind platform.LaunchdRead) collect.Source {
	id, domain, coverage := "launchd-runtime", "caller", LaunchdRuntimeCoverage
	if kind == platform.LaunchdDisabled {
		id, domain, coverage = "launchd-disabled", "gui", LaunchdDisabledCoverage
	}
	spec := collect.SourceSpec{ID: id, Interval: 30 * time.Second, Timeout: platform.LaunchdRuntimeTimeout, Coverage: coverage}
	if c.Inspector == nil || c.Identity == nil || c.Selection == nil || c.CollectorInstance == "" {
		spec.Disabled = model.Unavailable
		spec.Reason = "launchd-runtime-not-configured"
		return collect.Stub{Definition: spec}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return &launchdRuntimeSource{config: c, spec: spec, kind: kind, context: domain, cache: map[string]selectedLaunchdFact{}}
}
func (s *launchdRuntimeSource) Spec() collect.SourceSpec { return s.spec }
func validLaunchdOpaque(id string) bool {
	if len(id) != 64 {
		return false
	}
	for _, b := range []byte(id) {
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return false
		}
	}
	return true
}
func validLaunchdSelection(sel collect.DefinitionSelection) bool {
	st := sel.State
	if st.ID != "launchd-definitions" || st.ObservationScopeID == nil || !validLaunchdOpaque(*st.ObservationScopeID) || st.ObservationGeneration == 0 || st.ObservationGeneration > 9007199254740991 || st.ObservationTime == nil || len(sel.Candidates) > launchdSelectedLimit {
		return false
	}
	for _, c := range sel.Candidates {
		if !validLaunchdOpaque(c.ID) || c.Label == "" || len(c.Label) > 256 || !utf8.ValidString(c.Label) {
			return false
		}

	}
	return true
}
func currentLaunchdSelection(sel collect.DefinitionSelection) bool {
	return sel.State.Freshness == model.Fresh && (sel.State.Availability == model.OK || sel.State.Availability == model.Partial)
}
func (s *launchdRuntimeSource) clear() {
	s.cache = map[string]selectedLaunchdFact{}
	s.selectionScope = ""
	s.uid = 0
}
func (s *launchdRuntimeSource) Collect(parent context.Context) collect.Result {
	discard := false
	failure := func(a model.Availability, code string) collect.Result {
		return collect.Result{Availability: a, DiscardPrevious: discard, Diagnostics: []model.Diagnostic{{Code: code, Message: "Selected LaunchAgents runtime or GUI override evidence could not be completely observed; contexts remain separate."}}}
	}
	if !s.busy.TryLock() {
		return failure(model.Unavailable, "launchd-runtime-overlap")
	}
	defer s.busy.Unlock()
	ctx, cancel := context.WithTimeout(parent, platform.LaunchdRuntimeTimeout)
	defer cancel()
	account := s.config.Inspector.VerifiedUID(ctx)
	before := s.config.Selection(ctx, s.selectionScope)
	if before.Invalidated {
		discard = true
		s.clear()
	}
	if account.Availability == model.OutOfScope || (account.Availability == model.OK && account.UID > 0 && account.UID <= 2147483647 && s.uid != 0 && s.uid != account.UID) {
		discard = true
		s.clear()
	}
	if validLaunchdSelection(before) && s.selectionScope != "" && s.selectionScope != *before.State.ObservationScopeID {
		discard = true
		s.clear()
	}
	if ctx.Err() != nil {
		return failure(model.Unavailable, "launchd-runtime-canceled")
	}
	if account.Availability != model.OK || account.UID <= 0 || account.UID > 2147483647 {
		if account.Availability == model.OutOfScope {
			discard = true
			s.clear()
		}
		a := account.Availability
		if a == "" {
			a = model.Unavailable
		}
		return failure(a, "launchd-runtime-account-unavailable")
	}
	if !validLaunchdSelection(before) {
		return failure(model.Unavailable, "launchd-selection-unavailable")
	}
	s.selectionScope = *before.State.ObservationScopeID
	if s.uid != 0 && s.uid != account.UID {
		discard = true
		s.clear()
		s.selectionScope = *before.State.ObservationScopeID
	}
	s.uid = account.UID
	// Remember bounded selection even if the command fails. Facts are assigned
	// only against the later capture; carried labels receive no current negatives.
	if currentLaunchdSelection(before) {
		next := map[string]selectedLaunchdFact{}
		prune := before.State.Availability == model.OK && before.State.Complete
		selected := map[string]bool{}
		for _, c := range before.Candidates {
			selected[c.Label] = true
		}
		for label, fact := range s.cache {
			if !prune || selected[label] {
				next[label] = fact
			}
		}
		overflow := false
		for label := range selected {
			if _, exists := next[label]; !exists {
				if len(next) == launchdSelectedLimit {
					overflow = true
					break
				}
				next[label] = selectedLaunchdFact{}
			}
		}
		if !overflow {
			s.cache = next
		}
	}
	if len(before.Candidates) == 0 && len(s.cache) == 0 {
		if !currentLaunchdSelection(before) || before.State.Availability != model.OK || !before.State.Complete {
			return failure(model.Unavailable, "launchd-selection-unavailable")
		}
		return s.project(ctx, before, account.UID, nil, nil, true, nil, discard)
	}
	read := s.config.Inspector.Read(ctx, s.kind, account.UID)
	if read.Availability == model.OutOfScope {
		discard = true
		s.clear()
	}
	if read.UID > 0 && read.UID != account.UID {
		discard = true
		s.clear()
		return failure(model.Unavailable, "launchd-runtime-account-changed")
	}
	// Capture even on command failure: a positive definitions namespace change
	// must invalidate old associations independently of command availability.
	after := s.config.Selection(ctx, *before.State.ObservationScopeID)
	if after.Invalidated || (validLaunchdSelection(after) && *after.State.ObservationScopeID != *before.State.ObservationScopeID) {
		discard = true
		s.clear()
		return failure(model.Unavailable, "launchd-selection-changed")
	}
	if ctx.Err() != nil {
		return failure(model.Unavailable, "launchd-runtime-canceled")
	}
	if !validLaunchdSelection(after) {
		return failure(model.Unavailable, "launchd-selection-unavailable")
	}
	if read.Availability != model.OK {
		if read.Availability == model.OutOfScope {
			discard = true
			s.clear()
		}
		a := read.Availability
		if a == "" {
			a = model.Unavailable
		}
		return failure(a, "launchd-runtime-command-unavailable")
	}
	if read.UID != account.UID {
		return failure(model.Unavailable, "launchd-runtime-account-unverified")
	}
	if s.kind == platform.LaunchdList {
		parsed := ParseLaunchdList(ctx, read.Answer)
		if parsed.Availability != model.OK && parsed.Availability != model.Partial {
			return failure(parsed.Availability, "launchd-runtime-stream-unavailable")
		}
		return s.project(ctx, after, account.UID, parsed.Rows, nil, parsed.Complete, parsed.Issues, discard)
	}
	parsed := ParseLaunchdDisabled(ctx, read.Answer)
	if parsed.Availability != model.OK && parsed.Availability != model.Partial {
		return failure(parsed.Availability, "launchd-disabled-stream-unavailable")
	}
	return s.project(ctx, after, account.UID, nil, parsed.Rows, parsed.Complete, parsed.Issues, discard)
}
func (s *launchdRuntimeSource) project(ctx context.Context, sel collect.DefinitionSelection, uid int64, runtime []LaunchdListRow, disabled []LaunchdDisabledRow, complete bool, issues []string, discard bool) collect.Result {
	if ctx.Err() != nil {
		return collect.Result{Availability: model.Unavailable, DiscardPrevious: discard, Diagnostics: []model.Diagnostic{{Code: "launchd-runtime-canceled", Message: "Selected LaunchAgents observation was canceled."}}}
	}
	at := s.config.Now().UTC()
	if sel.State.ObservationTime != nil && at.Before(*sel.State.ObservationTime) {
		return collect.Result{Availability: model.Unavailable, DiscardPrevious: discard, Diagnostics: []model.Diagnostic{{Code: "launchd-runtime-clock-changed", Message: "Observation time moved before its definition selection; no new association was accepted."}}}
	}
	sourceScope := s.config.Identity.ID("launchd-context", s.spec.ID, s.config.CollectorInstance, strconv.FormatInt(uid, 10), s.context)
	eligible := map[string]bool{}
	if currentLaunchdSelection(sel) {
		for _, candidate := range sel.Candidates {
			eligible[candidate.Label] = true
		}
	}
	prune := currentLaunchdSelection(sel) && sel.State.Availability == model.OK && sel.State.Complete
	next := map[string]selectedLaunchdFact{}
	for label, fact := range s.cache {
		if !prune || eligible[label] {
			next[label] = fact
		}
	}
	limited := false
	for label := range eligible {
		if _, exists := next[label]; !exists {
			if len(next) == launchdSelectedLimit {
				limited = true
				break
			}
			next[label] = selectedLaunchdFact{}
		}
	}
	if limited {
		next = map[string]selectedLaunchdFact{}
		for label, fact := range s.cache {
			next[label] = fact
		}
		complete = false
	}
	runMap := map[string]LaunchdListRow{}
	for _, row := range runtime {
		runMap[row.Label] = row
	}
	disMap := map[string]LaunchdDisabledRow{}
	for _, row := range disabled {
		disMap[row.Label] = row
	}
	out := collect.Result{Availability: model.OK, Complete: complete && !limited, ObservedAt: at, ObservationScopeID: model.Pointer(sourceScope), DiscardPrevious: discard, LaunchdRuntime: []model.LaunchdRuntime{}, LaunchdDisabled: []model.LaunchdDisabled{}}
	labels := make([]string, 0, len(next))
	for label := range next {
		labels = append(labels, label)
	}
	sort.Strings(labels)
	for _, label := range labels {
		if ctx.Err() != nil {
			return collect.Result{Availability: model.Unavailable, DiscardPrevious: discard, Diagnostics: []model.Diagnostic{{Code: "launchd-runtime-canceled", Message: "Selected LaunchAgents observation was canceled."}}}
		}
		fact := next[label]
		if eligible[label] {
			id := s.config.Identity.ID("launchd-selected-label", s.spec.ID, s.config.CollectorInstance, strconv.FormatInt(uid, 10), s.context, label)
			if s.kind == platform.LaunchdList {
				row := model.LaunchdRuntime{ID: id, SourceID: s.spec.ID, Label: label, UID: uid, Context: s.context, ScopeID: sourceScope, SelectionScopeID: *sel.State.ObservationScopeID, SelectionGeneration: sel.State.ObservationGeneration, ObservedAt: at}
				if positive, ok := runMap[label]; ok {
					row.Listed = model.Pointer(true)
					row.PID = positive.PID
					row.LastExit = model.Pointer(positive.LastExit)
				} else if complete {
					row.Listed = model.Pointer(false)
				}
				if _, positive := runMap[label]; positive || complete || fact.runtime == nil {
					fact.runtime = &row
				}
			} else {
				row := model.LaunchdDisabled{ID: id, SourceID: s.spec.ID, Label: label, UID: uid, Context: s.context, ScopeID: sourceScope, SelectionScopeID: *sel.State.ObservationScopeID, SelectionGeneration: sel.State.ObservationGeneration, ObservedAt: at, OverrideState: "unknown"}
				if positive, ok := disMap[label]; ok {
					row.OverrideState = "enabled"
					if positive.Disabled {
						row.OverrideState = "disabled"
					}
				} else if complete {
					row.OverrideState = "not-reported"
				}
				if _, positive := disMap[label]; positive || complete || fact.disabled == nil {
					fact.disabled = &row
				}
			}
		}
		next[label] = fact
		if fact.runtime != nil {
			row := *fact.runtime
			if row.PID != nil {
				row.PID = model.Pointer(*row.PID)
			}
			if row.Listed != nil {
				row.Listed = model.Pointer(*row.Listed)
			}
			if row.LastExit != nil {
				row.LastExit = model.Pointer(*row.LastExit)
			}
			out.LaunchdRuntime = append(out.LaunchdRuntime, row)
		}
		if fact.disabled != nil {
			out.LaunchdDisabled = append(out.LaunchdDisabled, *fact.disabled)
		}
	}
	if !out.Complete || len(issues) > 0 {
		out.Availability = model.Partial
		out.Complete = false
		out.Diagnostics = []model.Diagnostic{{Code: "launchd-runtime-partial", Message: "Some selected label facts are unknown or dated; missing rows in partial streams establish no negative state."}}
	}
	if limited {
		out.Diagnostics = append(out.Diagnostics, model.Diagnostic{Code: "launchd-selection-limit", Message: "The selected-label merge exceeded its bound; the previous bounded cache was retained."})
	}
	if ctx.Err() != nil {
		return collect.Result{Availability: model.Unavailable, DiscardPrevious: discard, Diagnostics: []model.Diagnostic{{Code: "launchd-runtime-canceled", Message: "Selected LaunchAgents observation was canceled."}}}
	}
	s.cache = next
	return out
}
