package verify

import (
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/model"
)

// The expected renderings of the first label and name are what /bin/ps and
// lsof printed in the C locale for a synthetic probe process on macOS 26.
func TestCommandReferenceRenderings(t *testing.T) {
	for _, test := range []struct{ label, want string }{
		{` aid\011arg zero ü`, `aid\011arg zero M-CM-<`},
		{"plain-label", "plain-label"},
		{"   padded", "padded"},
		{"é", "M-CM-)"},
		{"a b", `aM-B\240b`},
		{"a\u0085b", "aM-BM^Eb"},
		{strings.Repeat("ü", 100), strings.Repeat("M-CM-<", 43)[:256]},
	} {
		if got, ok := psLabel(test.label); !ok || got != test.want {
			t.Fatalf("%q: %q %v", test.label, got, ok)
		}
	}
	for _, test := range []struct{ text, want string }{
		{"aid probe ünï-long-name-xyz", `aid probe \xc3\xbcn\xc3\xaf-long-name-xyz`},
		{`escaped\\name`, `escaped\\name`},
		{"node", "node"},
	} {
		if got, ok := lsofText(test.text); !ok || got != test.want {
			t.Fatalf("%q: %q %v", test.text, got, ok)
		}
	}
	// A replacement character stands for bytes the product no longer holds.
	if _, ok := psLabel("a�b"); ok {
		t.Fatal("lossy label rendered")
	}
	if _, ok := lsofText("a�b"); ok {
		t.Fatal("lossy text rendered")
	}
}

func TestEquivalenceRulesAreExact(t *testing.T) {
	const escaped = "escaped-path-unverified"
	for _, test := range []struct {
		field             string
		cached, reference any
		reason            string
		rule              string
	}{
		{"display-label", "Fixture ü", "Fixture M-CM-<", "", "label-ps-rendering"},
		{"display-label", " lead", "lead", "", "label-ps-rendering"},
		{"display-label", "Fixture ü", "Fixture M-CM-=", "", ""},
		{"display-label", "Fixture ü", nil, "", ""},
		{"display-label", nil, "Fixture", "", ""},
		{"display-label", "a\uFFFDb", "aM-?b", "", ""},
		{"reported-name", "Fixture ü", `Fixture \xc3\xbc`, "", "name-lsof-rendering"},
		{"reported-name", "Fixture ü", `Fixture \xc3\xbd`, "", ""},
		{"reported-name", "Fixture ü", nil, "", ""},
		{"cwd", "/fixture/ü", nil, escaped, "cwd-lsof-escape-limit"},
		{"cwd", `/fixture/a\b`, nil, escaped, "cwd-lsof-escape-limit"},
		// The reference lacks the path for another reason: a real difference.
		{"cwd", "/fixture/ü", nil, "identity-unconfirmed", ""},
		{"cwd", "/fixture/ü", nil, "selected-metadata-limit", ""},
		{"cwd", "/fixture/ü", nil, "process-gone-or-not-returned", ""},
		{"cwd", "/fixture/ü", nil, "", ""},
		{"cwd", "/fixture/plain", nil, escaped, ""},
		{"cwd", "/fixture/ü", "/fixture/other", escaped, ""},
		{"cwd", nil, "/fixture/plain", "", ""},
		{"uid", int64(501), int64(0), "", ""},
		{"executable-path", "/fixture/ü", nil, escaped, ""},
	} {
		cached := record{fields: map[string]any{test.field: test.cached}}
		reference := record{fields: map[string]any{test.field: test.reference}, cwdReason: test.reason}
		if rule := equivalence(test.field, cached, reference); rule != test.rule {
			t.Fatalf("%s %v %v %q: %q", test.field, test.cached, test.reference, test.reason, rule)
		}
	}
}

func TestComparisonAppliesRulesToNativeOnly(t *testing.T) {
	s, r := synthetic(t)
	// The product keeps microseconds; the command reference has seconds.
	fine := s.Processes[0].StartTime.Add(123456 * time.Microsecond)
	s.Processes[0].StartTime = &fine
	s.Processes[0].DisplayLabel = model.Pointer("Fixture ü")
	r.Processes[0].DisplayLabel = model.Pointer("Fixture M-CM-<")
	s.Processes[0].CWD = model.Pointer("/fixture/ü")
	r.Processes[0].CWD = nil
	r.Processes[0].CWDReason = model.Pointer("escaped-path-unverified")
	s.Listeners[0].ReportedName = model.Pointer("Fixture ü")
	r.Listeners[0].ReportedName = model.Pointer(`Fixture \xc3\xbc`)
	c := compare(s, "native", r)
	if !c.check.Verified || c.check.MatchedRecords != 2 || len(c.check.Equivalences) != 3 {
		t.Fatalf("%+v", c.check)
	}
	for i, rule := range []string{"cwd-lsof-escape-limit", "label-ps-rendering", "name-lsof-rendering"} {
		if c.check.Equivalences[i] != (Equivalence{Rule: rule, Fields: 1}) {
			t.Fatalf("%+v", c.check.Equivalences)
		}
	}
	r.Processes[0].DisplayLabel = model.Pointer("Fixture M-CM-=")
	c = compare(s, "native", r)
	if c.check.Verified || len(c.differences) != 1 || c.differences[0].report.Category != "field-mismatch" || c.differences[0].report.Fields[0] != "display-label" {
		t.Fatalf("%+v", c.check)
	}
	// A missing reference path for any other reason is a difference.
	r.Processes[0].DisplayLabel = model.Pointer("Fixture M-CM-<")
	r.Processes[0].CWDReason = model.Pointer("identity-unconfirmed")
	c = compare(s, "native", r)
	if c.check.Verified || len(c.differences) != 1 || c.differences[0].report.Fields[0] != "cwd" {
		t.Fatalf("%+v", c.check)
	}
	// The next second is another process identity.
	s, r = synthetic(t)
	next := s.Processes[0].StartTime.Add(time.Second)
	s.Processes[0].StartTime = &next
	c = compare(s, "native", r)
	if c.check.Verified || c.check.MatchedRecords != 0 {
		t.Fatalf("%+v", c.check)
	}
	// Another source never receives a native rule.
	s, r = synthetic(t)
	s.Exposures[0].Target = "Fixture ü"
	r.Exposures[0].Target = `Fixture \xc3\xbc`
	c = compare(s, "tailscale", r)
	if c.check.Verified || len(c.check.Equivalences) != 0 {
		t.Fatalf("%+v", c.check)
	}
}

// The product reads the executable path of a listener owner; the command
// reference reports none. The field is not compared, so neither a path beside
// a null reference nor the differing reasons are a difference.
func TestComparisonIgnoresTheExecutablePath(t *testing.T) {
	s, r := synthetic(t)
	s.Processes[0].ExecutablePath = model.Pointer("/fixture/tools/server")
	r.Processes[0].ExecutablePath = nil
	r.Processes[0].ExecutablePathReason = model.Pointer("not-independently-observed")
	c := compare(s, "native", r)
	if !c.check.Verified || c.check.MatchedRecords != 2 || len(c.differences) != 0 || len(c.check.Equivalences) != 0 {
		t.Fatalf("%+v", c.check)
	}
	for _, row := range records(s, "native") {
		if _, compared := row.fields["executable-path"]; compared {
			t.Fatal("the executable path is still a compared field")
		}
	}
	// The fields beside it are still compared.
	r.Processes[0].CWD = nil
	if c = compare(s, "native", r); c.check.Verified || len(c.differences) != 1 || c.differences[0].report.Fields[0] != "cwd" {
		t.Fatalf("%+v", c.check)
	}
}
