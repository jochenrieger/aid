package verify

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
)

type record struct {
	key           string
	id            string
	entity        string
	fields        map[string]any
	process       *model.Process
	family        string
	port          int
	identityKnown bool
	// cwdReason explains a missing working directory. It is not compared.
	cwdReason string
}
type difference struct {
	report  Mismatch
	key     string
	process *model.Process
}
type comparison struct {
	check       SourceCheck
	differences []difference
}

func sourceState(snapshot model.Snapshot, id string) (model.SourceState, bool) {
	for _, source := range snapshot.Sources {
		if source.ID == id {
			return source, true
		}
	}
	return model.SourceState{}, false
}
func availability(value model.Availability) string {
	switch value {
	case model.Initializing, model.OK, model.Partial, model.Unavailable, model.Unsupported, model.OutOfScope:
		return string(value)
	default:
		return "unavailable"
	}
}
func freshnessValue(value model.Freshness) string {
	if value == model.Fresh || value == model.Stale {
		return string(value)
	}
	return "unknown"
}
func opaqueID(value string) string {
	if len(value) != 64 {
		return ""
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return ""
		}
	}
	return value
}
func family(value string) string {
	if value == "IPv4" || value == "IPv6" {
		return value
	}
	return "unknown"
}
func safePort(value int) int {
	if value >= 1 && value <= 65535 {
		return value
	}
	return 0
}
func ptrValue[T any](value *T) any {
	if value == nil {
		return nil
	}
	return *value
}

// implementation passes a source's own backend or version token and drops
// anything else, keeping the report free of unexpected text.
func implementation(version *string) string {
	if version == nil || len(*version) == 0 || len(*version) > 40 {
		return ""
	}
	for _, r := range *version {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '+') {
			return ""
		}
	}
	return *version
}
func tuple(values ...any) string { encoded, _ := json.Marshal(values); return string(encoded) }

// The command reference reports a process start to the second, so the
// product's finer start is truncated for the key. A PID that ended and started
// again within one second is therefore one key on both sides: the reference
// cannot tell the two processes apart, and neither can this comparison.
func processKey(process model.Process) string {
	var start any
	if process.StartTime != nil {
		start = process.StartTime.UTC().Truncate(time.Second).Format(time.RFC3339)
	}
	return tuple(process.PID, start)
}

// psLabel renders a product label as ps prints it in the C locale: bytes above
// ASCII in vis(3) meta notation, leading spaces lost to the column separator,
// 256 characters kept. A label holding U+FFFD has lost its original bytes and
// has no rendering.
func psLabel(label string) (string, bool) {
	if strings.ContainsRune(label, '\uFFFD') {
		return "", false
	}
	var b strings.Builder
	for i := 0; i < len(label); i++ {
		c := label[i]
		low := c & 0x7f
		switch {
		case c < 0x80:
			b.WriteByte(c)
		case low == ' ':
			fmt.Fprintf(&b, "\\%03o", c)
		case low < 0x20:
			b.WriteString("M^")
			b.WriteByte(low + '@')
		case low == 0x7f:
			b.WriteString("M^?")
		default:
			b.WriteString("M-")
			b.WriteByte(low)
		}
	}
	rendered := []rune(strings.TrimLeft(b.String(), " "))
	if len(rendered) > 256 {
		rendered = rendered[:256]
	}
	return string(rendered), true
}

// lsofText renders product text as lsof prints it in the C locale: bytes above
// ASCII as hexadecimal escapes. ASCII is already in lsof form.
func lsofText(text string) (string, bool) {
	if strings.ContainsRune(text, '\uFFFD') {
		return "", false
	}
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		if c := text[i]; c < 0x80 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "\\x%02x", c)
		}
	}
	return b.String(), true
}

// equivalence names the rule under which a product value and a command
// reference value describe the same observation, or returns "". The label and
// name rules re-encode the whole product value and compare it. The working
// directory rule cannot compare: it applies only where the reference states
// that it discarded an escaped path and the product path needs such an escape.
func equivalence(field string, cachedRow, referenceRow record) string {
	cached, reference := cachedRow.fields[field], referenceRow.fields[field]
	product, isText := cached.(string)
	if !isText {
		return ""
	}
	expected, hasReference := reference.(string)
	switch field {
	case "display-label":
		if rendered, ok := psLabel(product); ok && hasReference && rendered == expected {
			return "label-ps-rendering"
		}
	case "reported-name":
		if rendered, ok := lsofText(product); ok && hasReference && rendered == expected {
			return "name-lsof-rendering"
		}
	case "cwd":
		// The command collector discards every path lsof prints with an escape,
		// so it cannot report a path with a backslash or a byte above ASCII. Any
		// other reason for a missing reference path stays a mismatch.
		if rendered, ok := lsofText(product); ok && reference == nil && referenceRow.cwdReason == "escaped-path-unverified" && (rendered != product || strings.Contains(product, "\\")) {
			return "cwd-lsof-escape-limit"
		}
	}
	return ""
}

func records(snapshot model.Snapshot, id string) []record {
	rows := []record{}
	if id == "native" {
		owners := map[string]string{}
		for _, process := range snapshot.Processes {
			if process.SourceID != "native" {
				continue
			}
			p := process
			key := processKey(p)
			owners[p.ID] = key
			reason, _ := ptrValue(p.CWDReason).(string)
			// The executable path is not compared: the command reference reports
			// none, and the product reads it for listener owners.
			rows = append(rows, record{key: "process:" + key, id: p.ID, entity: "process", process: &p, identityKnown: p.StartTime != nil, cwdReason: reason, fields: map[string]any{"uid": p.UID, "ppid": ptrValue(p.PPID), "display-label": ptrValue(p.DisplayLabel), "cwd": ptrValue(p.CWD), "identity-confidence": p.IdentityAuthoritative, "boot-presence": p.BootID != nil}})
		}
		for _, listener := range snapshot.Listeners {
			if listener.SourceID != "native" {
				continue
			}
			owner := "unknown"
			var process *model.Process
			if listener.ProcessID != nil {
				owner = "unresolved"
				if value, exists := owners[*listener.ProcessID]; exists {
					owner = value
					for i := range snapshot.Processes {
						if snapshot.Processes[i].ID == *listener.ProcessID {
							p := snapshot.Processes[i]
							process = &p
							break
						}
					}
				}
			}
			rows = append(rows, record{key: "listener:" + tuple(owner, listener.Protocol, listener.Family, listener.Address, listener.Port), id: listener.ID, entity: "listener", identityKnown: true, process: process, family: listener.Family, port: listener.Port, fields: map[string]any{"reported-name": ptrValue(listener.ReportedName), "process-reference": listener.ProcessID != nil}})
		}
	} else if id == "tailscale" {
		for _, exposure := range snapshot.Exposures {
			if exposure.SourceID != "tailscale" {
				continue
			}
			rows = append(rows, record{key: "exposure:" + tuple(exposure.Scope, exposure.ScopeID, exposure.Host, exposure.Port, exposure.Mount), id: exposure.ID, entity: "exposure", identityKnown: true, port: exposure.Port, fields: map[string]any{"listener-mode": exposure.ListenerMode, "target-type": exposure.TargetType, "target": exposure.Target, "funnel": ptrValue(exposure.Funnel), "supported": exposure.Supported}})
		}
	}
	if id == "ddev" {
		// A project is identified by its name and directory. Opaque IDs differ
		// between the product and the reference and are not compared.
		for _, project := range snapshot.Projects {
			if project.SourceID != "ddev" {
				continue
			}
			rows = append(rows, record{key: "project:" + tuple(project.Name, project.Root), id: project.ID, entity: "project", identityKnown: true, fields: map[string]any{"state": project.State, "state-reason": ptrValue(project.StateReason), "derived-status": project.ReportedState, "locality": project.Locality, "coverage": project.Coverage, "urls": len(project.URLs)}})
		}
	}
	return rows
}
func resultSnapshot(result collect.Result) model.Snapshot {
	return model.Snapshot{Processes: result.Processes, Listeners: result.Listeners, Exposures: result.Exposures, Projects: result.Projects}
}

func compare(snapshot model.Snapshot, id string, reference collect.Result) comparison {
	source, exists := sourceState(snapshot, id)
	out := comparison{check: SourceCheck{SourceID: id, Implementation: implementation(source.Version), Availability: availability(source.Availability), Freshness: freshnessValue(source.Freshness), Complete: source.Complete, ReferenceAvailability: availability(reference.Availability), ReferenceComplete: reference.Complete, Generation: snapshot.Generation, Attempts: 1, Mismatches: []Mismatch{}, IntervalPlusLastRunMillis: source.IntervalMillis + source.DurationMillis}, differences: []difference{}}
	if source.ObservationTime != nil && !reference.ObservedAt.IsZero() {
		delta := reference.ObservedAt.Sub(*source.ObservationTime).Milliseconds()
		out.check.ObservationDeltaMillis = &delta
	}
	left, right := records(snapshot, id), records(resultSnapshot(reference), id)
	out.check.CachedRecords = len(left)
	out.check.ReferenceRecords = len(right)
	index := func(rows []record) map[string]record {
		m := map[string]record{}
		for _, row := range rows {
			if _, found := m[row.key]; found {
				out.differences = append(out.differences, difference{key: row.key, process: row.process, report: Mismatch{Entity: row.entity, ID: opaqueID(row.id), Category: "duplicate-identity", Fields: []string{"identity"}}})
			} else {
				m[row.key] = row
			}
		}
		return m
	}
	l, r := index(left), index(right)
	rules := map[string]int{}
	keys := []string{}
	for key := range l {
		keys = append(keys, key)
	}
	for key := range r {
		if _, found := l[key]; !found {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		cached, hasCached := l[key]
		authoritative, hasReference := r[key]
		row := cached
		if !hasCached {
			row = authoritative
		}
		category := ""
		fields := []string{}
		switch {
		case !hasCached:
			category = "reference-only"
			fields = []string{"identity"}
		case !hasReference:
			category = "cached-only"
			fields = []string{"identity"}
		case !cached.identityKnown || !authoritative.identityKnown:
			category = "identity-unknown"
			fields = []string{"start-identity"}
		default:
			for field, value := range cached.fields {
				if reflect.DeepEqual(value, authoritative.fields[field]) {
					continue
				}
				if rule := equivalence(field, cached, authoritative); id == "native" && rule != "" {
					rules[rule]++
					continue
				}
				fields = append(fields, field)
			}
			sort.Strings(fields)
			if len(fields) > 0 {
				category = "field-mismatch"
			} else {
				out.check.MatchedRecords++
			}
		}
		if category != "" {
			out.differences = append(out.differences, difference{key: key, process: row.process, report: Mismatch{Entity: row.entity, ID: opaqueID(row.id), Category: category, Fields: fields, Family: func() string {
				if row.entity == "listener" {
					return family(row.family)
				}
				return ""
			}(), Port: safePort(row.port)}})
		}
	}
	out.check.Equivalences = []Equivalence{}
	for rule, count := range rules {
		out.check.Equivalences = append(out.check.Equivalences, Equivalence{Rule: rule, Fields: count})
	}
	sort.Slice(out.check.Equivalences, func(i, j int) bool { return out.check.Equivalences[i].Rule < out.check.Equivalences[j].Rule })
	if !exists {
		out.differences = append(out.differences, difference{report: Mismatch{Entity: "source", Category: "missing-source", Fields: []string{"source-state"}}})
	}
	expected := int64(5000)
	if id == "tailscale" || id == "ddev" {
		expected = 30000
	}
	if source.IntervalMillis != expected {
		out.differences = append(out.differences, difference{report: Mismatch{Entity: "source", Category: "cadence-mismatch", Fields: []string{"interval"}}})
	}
	out.finish()
	return out
}
func (c *comparison) finish() {
	c.check.MismatchCount = len(c.differences)
	c.check.Mismatches = []Mismatch{}
	for i, diff := range c.differences {
		if i == 64 {
			break
		}
		c.check.Mismatches = append(c.check.Mismatches, diff.report)
	}
	c.check.Verified = c.check.Availability == "ok" && c.check.Freshness == "fresh" && c.check.Complete && c.check.ReferenceAvailability == "ok" && c.check.ReferenceComplete && c.check.MismatchCount == 0 && c.check.ObservationDeltaMillis != nil
	if c.check.ObservationDeltaMillis != nil {
		delta := *c.check.ObservationDeltaMillis
		if delta < 0 {
			delta = -delta
		}
		limit := int64(9000)
		if c.check.SourceID == "tailscale" || c.check.SourceID == "ddev" {
			limit = 34000
		}
		if delta > limit {
			c.check.Verified = false
		}
	}
}

// A later sample reconciles only records that now agree or have disappeared on
// both sides. It never labels a persistent field mismatch as mere process churn.
func reconcile(first, second comparison, after model.Snapshot, reference collect.Result) comparison {
	current := map[string]bool{}
	for _, row := range records(after, second.check.SourceID) {
		current[row.key] = true
	}
	for _, row := range records(resultSnapshot(reference), second.check.SourceID) {
		current[row.key] = true
	}
	unresolved := map[string]bool{}
	for _, diff := range second.differences {
		unresolved[diff.key] = true
	}
	for _, diff := range first.differences {
		if diff.key == "" {
			continue
		}
		if !unresolved[diff.key] || !current[diff.key] {
			second.check.ReconciledChanges++
		}
	}
	second.check.Attempts = 2
	return second
}
