package adapters

import (
	"context"
	"encoding/hex"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

const LaunchdDefinitionsCoverage = "current-user-on-disk-launchagents; declarations-only; runtime-enablement-and-next-run-unknown"

type LaunchdDefinitionsConfig struct {
	Inspector    platform.DefinitionInspector
	Identity     *model.Identity
	Now          func() time.Time
	BeginRefresh func()
}

type launchdDefinitionsSource struct {
	config LaunchdDefinitionsConfig
	spec   collect.SourceSpec
	busy   sync.Mutex
	// Only opaque fingerprints survive collection. A missing directory identity
	// on a failed read is unknown, not evidence that the scope changed.
	home, directory string
}

func LaunchdDefinitionsSource(c LaunchdDefinitionsConfig) collect.Source {
	spec := collect.SourceSpec{ID: "launchd-definitions", Interval: 30 * time.Second, Timeout: platform.DefinitionTimeout, Coverage: LaunchdDefinitionsCoverage}
	if c.Inspector == nil || c.Identity == nil {
		spec.Disabled = model.Unavailable
		spec.Reason = "definitions-observer-not-configured"
		return collect.Stub{Definition: spec}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return &launchdDefinitionsSource{config: c, spec: spec}
}
func (s *launchdDefinitionsSource) Spec() collect.SourceSpec { return s.spec }

// LaunchdDefinitionIssueCodes is a detached vocabulary for the schema and UI.
// No filename, nested condition key or operating-system error enters an issue.
func LaunchdDefinitionIssueCodes() []string {
	return []string{
		"definition-binary-unsupported", "definition-calendar-invalid", "definition-calendar-limit", "definition-canceled",
		"definition-filename-invalid", "definition-depth-limit", "definition-disabled-invalid", "definition-duplicate-key", "definition-file-byte-limit",
		"definition-file-changed", "definition-file-limit", "definition-file-not-regular", "definition-file-unavailable",
		"definition-keep-alive-invalid", "definition-keep-alive-omitted", "definition-label-ambiguous", "definition-label-invalid",
		"definition-malformed", "definition-network-state-unimplemented", "definition-run-at-load-invalid", "definition-start-interval-invalid",
		"definition-token-limit", "definition-total-byte-limit",
	}
}

func definitionIssueKnown(code string) bool {
	for _, known := range LaunchdDefinitionIssueCodes() {
		if code == known {
			return true
		}
	}
	return false
}
func definitionDiagnosticKnown(code string) bool {
	if definitionIssueKnown(code) {
		return true
	}
	switch code {
	case "definition-account-out-of-scope", "definition-account-unavailable", "definition-candidate-limit", "definition-directory-changed", "definition-directory-out-of-scope", "definition-directory-read-failed", "definition-directory-unavailable", "definition-entry-invalid", "definition-entry-limit", "definition-entry-partial", "definition-home-changed", "definition-home-out-of-scope", "definition-home-unavailable", "definition-inspector-missing", "definition-platform-unsupported":
		return true
	}
	return false
}

func definitionIssues(input []string) ([]string, bool) {
	out := []string{}
	seen := map[string]bool{}
	for _, code := range input {
		if !definitionIssueKnown(code) {
			return nil, false
		}
		if !seen[code] {
			seen[code] = true
			out = append(out, code)
		}
		if len(out) > 32 {
			return nil, false
		}
	}
	return out, true
}
func definitionScopeHome(scope *platform.DefinitionScope) []string {
	return []string{strconv.FormatInt(scope.UID, 10), scope.Home, strconv.FormatUint(scope.HomeDevice, 10), strconv.FormatUint(scope.HomeInode, 10)}
}

func (s *launchdDefinitionsSource) Collect(parent context.Context) collect.Result {
	at := s.config.Now().UTC()
	failure := func(state model.Availability, code string, discard bool) collect.Result {
		return collect.Result{Availability: state, ObservedAt: at, DiscardPrevious: discard, Diagnostics: []model.Diagnostic{{Code: code, Message: "Current-user on-disk LaunchAgents definitions could not be completely observed; runtime state is not observed."}}}
	}
	if !s.busy.TryLock() {
		return failure(model.Unavailable, "definitions-collection-overlap", false)
	}
	defer s.busy.Unlock()
	if s.config.BeginRefresh != nil {
		s.config.BeginRefresh()
	}
	ctx, cancel := context.WithTimeout(parent, platform.DefinitionTimeout)
	defer cancel()
	if ctx.Err() != nil {
		return failure(model.Unavailable, "definition-canceled", false)
	}
	inspection := s.config.Inspector.InspectDefinitions(ctx)
	discard := false
	scope := inspection.Scope
	validScope := scope != nil && scope.UID > 0 && strings.HasPrefix(scope.Home, "/") && scope.Home != "/" && !strings.ContainsRune(scope.Home, 0) && utf8.ValidString(scope.Home) && scope.HomeInode != 0 && (scope.DirectoryInode != 0 || scope.DirectoryDevice == 0)
	if validScope {
		home := s.config.Identity.ID("launchd-home", definitionScopeHome(scope)...)
		if s.home != "" && s.home != home {
			discard = true
			s.directory = ""
		}
		s.home = home
		// Zero is known absence only for a verified complete empty read.
		if scope.DirectoryInode != 0 || (inspection.Availability == model.OK && inspection.Complete && len(inspection.Entries) == 0) {
			directory := s.config.Identity.ID("launchd-directory", home, strconv.FormatUint(scope.DirectoryDevice, 10), strconv.FormatUint(scope.DirectoryInode, 10))
			if s.directory != "" && s.directory != directory {
				discard = true
			}
			s.directory = directory
		}
	}
	if inspection.Availability == model.OutOfScope {
		s.home = ""
		s.directory = ""
		return failure(model.OutOfScope, "definitions-scope-out-of-scope", discard)
	}
	if ctx.Err() != nil {
		return failure(model.Unavailable, "definition-canceled", discard)
	}
	diagnostics := []model.Diagnostic{}
	seenCodes := map[string]bool{}
	for _, code := range inspection.Issues {
		if !definitionDiagnosticKnown(code) {
			return failure(model.Unavailable, "definitions-inspection-invalid", discard)
		}
		if !seenCodes[code] && len(diagnostics) < 8 {
			seenCodes[code] = true
			diagnostics = append(diagnostics, model.Diagnostic{Code: code, Message: "The bounded definitions inspection reported incomplete or unavailable coverage."})
		}
	}
	if inspection.Availability == model.Unavailable || inspection.Availability == model.Unsupported {
		return collect.Result{Availability: inspection.Availability, ObservedAt: at, DiscardPrevious: discard, Diagnostics: diagnostics}
	}
	if (inspection.Availability != model.OK && inspection.Availability != model.Partial) || !validScope || len(inspection.Entries) > platform.DefinitionMaxFiles || (len(inspection.Entries) > 0 && scope.DirectoryInode == 0) {
		return failure(model.Unavailable, "definitions-inspection-invalid", discard)
	}
	out := collect.Result{ObservationScopeID: model.Pointer(s.config.Identity.ID("launchd-definition-scope", s.home, s.directory)), Availability: model.OK, Complete: inspection.Complete && inspection.Availability == model.OK, ObservedAt: at, DiscardPrevious: discard, Diagnostics: diagnostics, LaunchdDefinitions: []model.LaunchdDefinition{}}
	if !out.Complete || len(inspection.Issues) > 0 {
		out.Availability = model.Partial
		out.Complete = false
	}
	names := map[string]bool{}
	labels := map[string][]int{}
	total := 0
	for _, entry := range inspection.Entries {
		if ctx.Err() != nil {
			return failure(model.Unavailable, "definition-canceled", discard)
		}
		name := entry.RelativeName
		issues, valid := definitionIssues(entry.Issues)
		total += len(entry.Data)
		if !valid || names[name] || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") || !strings.HasSuffix(name, ".plist") || (!utf8.ValidString(name) && len(name) > 255) || len(entry.Data) > platform.DefinitionMaxFileBytes || total > platform.DefinitionMaxTotalBytes || (entry.Present != nil && !*entry.Present) || (entry.Present == nil && (len(entry.Data) > 0 || len(issues) == 0)) {
			return failure(model.Unavailable, "definitions-inspection-invalid", discard)
		}
		names[name] = true
		fileName, validName := LaunchdFileName(name)
		if !validName {
			issues, _ = definitionIssues(append(issues, "definition-filename-invalid"))
		}
		parseStatus := "unparsed"
		declaration := model.LaunchdDeclaration{Issues: issues}
		if entry.Present != nil {
			candidate := DecodeLaunchdCandidate(ctx, entry.Data)
			parseStatus, declaration = candidate.ParseStatus, candidate.Declaration
			parsed, valid := definitionIssues(append(issues, declaration.Issues...))
			if !valid {
				return failure(model.Unavailable, "definitions-inspection-invalid", discard)
			}
			declaration.Issues = parsed
		}
		// JSON identity tuples cannot preserve invalid UTF-8 bytes. Give those
		// bounded basenames a separate tuple shape with exact private byte encoding;
		// ordinary names keep the existing location identity byte for byte.
		id := s.config.Identity.ID("launchd-definition", "launchd-definitions", s.home, s.directory, name)
		if !utf8.ValidString(name) {
			id = s.config.Identity.ID("launchd-definition", "launchd-definitions", s.home, s.directory, "invalid-filename-bytes", hex.EncodeToString([]byte(name)))
		}
		var present *bool
		if entry.Present != nil {
			present = model.Pointer(true)
		}
		row := model.LaunchdDefinition{FileName: fileName, ParseStatus: parseStatus, ID: id, SourceID: "launchd-definitions", DefinitionPresent: present, LaunchdDeclaration: declaration, ObservedAt: at}
		if row.Label != nil {
			labels[*row.Label] = append(labels[*row.Label], len(out.LaunchdDefinitions))
		}
		if len(row.Issues) > 0 {
			out.Availability = model.Partial
			out.Complete = false
		}
		out.LaunchdDefinitions = append(out.LaunchdDefinitions, row)
	}
	for _, indexes := range labels {
		if len(indexes) > 1 {
			out.Availability = model.Partial
			out.Complete = false
			for _, index := range indexes {
				row := &out.LaunchdDefinitions[index]
				row.Issues, _ = definitionIssues(append(row.Issues, "definition-label-ambiguous"))
			}
		}
	}
	if ctx.Err() != nil {
		return failure(model.Unavailable, "definition-canceled", discard)
	}
	if !out.Complete && len(out.Diagnostics) == 0 {
		out.Diagnostics = []model.Diagnostic{{Code: "definitions-declarations-partial", Message: "Some candidate files or declared fields are unknown or ambiguous; no runtime or next-run state is inferred."}}
	}
	return out
}
