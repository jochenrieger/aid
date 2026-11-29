package adapters

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
)

func launchdDocument(body string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict>` + body + `</dict></plist>`)
}
func launchdLabel() string { return `<key>Label</key><string>synthetic.agent</string>` }
func launchdHasIssue(issues []string, want string) bool {
	for _, issue := range issues {
		if issue == want {
			return true
		}
	}
	return false
}

func TestLaunchdProjectionAndPrivacy(t *testing.T) {
	body := launchdLabel() + `<key>Disabled</key><false/><key>RunAtLoad</key><true/><key>StartInterval</key><integer>60</integer><key>StartCalendarInterval</key><array><dict><key>Minute</key><integer>5</integer><key>Weekday</key><integer>7</integer></dict><dict><key>Month</key><integer>12</integer><key>Day</key><integer>31</integer><key>Hour</key><integer>23</integer></dict></array><key>KeepAlive</key><dict><key>SuccessfulExit</key><false/><key>PathState</key><dict><key>/private-authored-path</key><true/></dict><key>OtherJobEnabled</key><dict><key>private-authored-label</key><false/></dict><key>private-unknown-kind</key><string>private-unknown-value</string></dict><key>ProgramArguments</key><array><string>private-argv</string></array><key>EnvironmentVariables</key><dict><key>SECRET</key><string>private-secret</string></dict>`
	out := DecodeLaunchdPlist(context.Background(), launchdDocument(body))
	if out.Label == nil || *out.Label != "synthetic.agent" || out.Disabled == nil || *out.Disabled || out.RunAtLoad == nil || !*out.RunAtLoad || out.StartInterval == nil || *out.StartInterval != 60 || out.StartCalendarInterval == nil || len(*out.StartCalendarInterval) != 2 {
		t.Fatal("whitelist declarations lost")
	}
	first := (*out.StartCalendarInterval)[0]
	if first.Minute == nil || *first.Minute != 5 || first.Hour != nil || first.Weekday == nil || *first.Weekday != 7 {
		t.Fatal("raw components or wildcard distinction lost")
	}
	if out.KeepAlive == nil || out.KeepAlive.Kind != "conditional" || !out.KeepAlive.Omitted || strings.Join(out.KeepAlive.Conditions, ",") != "OtherJobEnabled,PathState,SuccessfulExit" || !launchdHasIssue(out.Issues, "definition-keep-alive-omitted") {
		t.Fatal("conditional projection changed")
	}
	encoded, _ := json.Marshal(out)
	if strings.Contains(string(encoded), "private-") || strings.Contains(string(encoded), "SECRET") {
		t.Fatal("omitted declaration data escaped")
	}
}

func TestLaunchdNullableAndBooleanDeclarations(t *testing.T) {
	out := DecodeLaunchdPlist(context.Background(), launchdDocument(launchdLabel()))
	if len(out.Issues) != 0 || out.Disabled != nil || out.RunAtLoad != nil || out.StartInterval != nil || out.StartCalendarInterval != nil || out.KeepAlive != nil {
		t.Fatal("absent declarations invented")
	}
	for _, value := range []string{"true", "false"} {
		out = DecodeLaunchdPlist(context.Background(), launchdDocument(launchdLabel()+`<key>KeepAlive</key><`+value+`/>`))
		if len(out.Issues) != 0 || out.KeepAlive == nil || out.KeepAlive.Value == nil || *out.KeepAlive.Value != (value == "true") {
			t.Fatal("boolean declaration lost")
		}
	}
	out = DecodeLaunchdPlist(context.Background(), launchdDocument(launchdLabel()+`<key>KeepAlive</key><dict><key>NetworkState</key><true/></dict>`))
	if out.KeepAlive == nil || !launchdHasIssue(out.Issues, "definition-network-state-unimplemented") {
		t.Fatal("unimplemented NetworkState implied working trigger")
	}
}

func TestLaunchdInvalidSuppliedFieldsKeepOtherDeclarations(t *testing.T) {
	for name, field := range map[string]string{
		"disabled":       `<key>Disabled</key><integer>0</integer>`,
		"run-at-load":    `<key>RunAtLoad</key><string>true</string>`,
		"start-interval": `<key>StartInterval</key><integer>0</integer>`,
		"calendar":       `<key>StartCalendarInterval</key><dict><key>Minute</key><integer>60</integer></dict>`,
		"keep-alive":     `<key>KeepAlive</key><dict><key>PathState</key><array/></dict>`,
	} {
		t.Run(name, func(t *testing.T) {
			out := DecodeLaunchdPlist(context.Background(), launchdDocument(launchdLabel()+field))
			if out.Label == nil || *out.Label != "synthetic.agent" || !launchdHasIssue(out.Issues, "definition-"+name+"-invalid") {
				t.Fatal("invalid supplied field guessed or valid field lost")
			}
		})
	}
	for _, value := range []string{"-1", "2147483648", "9223372036854775808", "1.5", "0x10", "", "+"} {
		out := DecodeLaunchdPlist(context.Background(), launchdDocument(launchdLabel()+`<key>StartInterval</key><integer>`+value+`</integer>`))
		if out.StartInterval != nil || len(out.Issues) == 0 {
			t.Fatal("invalid interval accepted")
		}
	}
	for _, value := range []string{"1", "2147483647"} {
		out := DecodeLaunchdPlist(context.Background(), launchdDocument(launchdLabel()+`<key>StartInterval</key><integer>`+value+`</integer>`))
		if out.StartInterval == nil || len(out.Issues) != 0 {
			t.Fatal("supported interval rejected")
		}
	}
}

func TestLaunchdCalendarRangesAndLimits(t *testing.T) {
	for name, bounds := range map[string][2]int{"Minute": {0, 59}, "Hour": {0, 23}, "Day": {1, 31}, "Weekday": {0, 7}, "Month": {1, 12}} {
		for _, n := range []int{bounds[0] - 1, bounds[0], bounds[1], bounds[1] + 1} {
			text := strconv.Itoa(n)
			out := DecodeLaunchdPlist(context.Background(), launchdDocument(launchdLabel()+`<key>StartCalendarInterval</key><dict><key>`+name+`</key><integer>`+text+`</integer></dict>`))
			if (out.StartCalendarInterval != nil) != (n >= bounds[0] && n <= bounds[1]) {
				t.Fatal("calendar range changed")
			}
		}
	}
	for _, n := range []int{64, 65} {
		out := DecodeLaunchdPlist(context.Background(), launchdDocument(launchdLabel()+`<key>StartCalendarInterval</key><array>`+strings.Repeat(`<dict/>`, n)+`</array>`))
		if (out.StartCalendarInterval != nil) != (n == 64) {
			t.Fatal("calendar bound changed")
		}
		if !launchdHasIssue(out.Issues, "definition-calendar-limit") {
			t.Fatal("reached calendar bound was not explicit")
		}
	}
	out := DecodeLaunchdPlist(context.Background(), launchdDocument(launchdLabel()+`<key>StartCalendarInterval</key><dict><key>private-component</key><integer>1</integer></dict>`))
	if out.StartCalendarInterval != nil || len(out.Issues) == 0 {
		t.Fatal("unknown calendar component became wildcard")
	}
}

func TestLaunchdMalformedDocumentsNeverRecoverLabel(t *testing.T) {
	for name, data := range map[string][]byte{
		"truncated":            []byte(`<plist><dict>` + launchdLabel()),
		"extra-root":           append(launchdDocument(launchdLabel()), []byte(`<plist><dict/></plist>`)...),
		"duplicate":            launchdDocument(launchdLabel() + launchdLabel()),
		"omitted-duplicate":    launchdDocument(launchdLabel() + `<key>EnvironmentVariables</key><dict><key>private-key</key><string>1</string><key>private-key</key><string>2</string></dict>`),
		"nested-duplicate":     launchdDocument(launchdLabel() + `<key>Ignored</key><array><dict><key>x</key><true/><key>x</key><false/></dict></array>`),
		"bad-dict":             launchdDocument(launchdLabel() + `<key>x</key>`),
		"text":                 launchdDocument(launchdLabel() + `stray text`),
		"wrong-root":           []byte(`<plist><array/></plist>`),
		"namespace":            []byte(`<plist xmlns="private"><dict>` + launchdLabel() + `</dict></plist>`),
		"internal-entity":      []byte(`<!DOCTYPE plist [<!ENTITY label "private">]><plist><dict><key>Label</key><string>&label;</string></dict></plist>`),
		"external-entity":      []byte(`<!DOCTYPE plist SYSTEM "file:///private-authored"><plist><dict><key>Label</key><string>&external;</string></dict></plist>`),
		"nested-directive":     launchdDocument(launchdLabel() + `<!DOCTYPE plist SYSTEM "private">`),
		"unsupported-encoding": []byte(`<?xml version="1.0" encoding="ISO-8859-1"?><plist><dict>` + launchdLabel() + `</dict></plist>`),
		"binary":               []byte("bplist00private-authored"),
	} {
		t.Run(name, func(t *testing.T) {
			out := DecodeLaunchdPlist(context.Background(), data)
			if out.Label != nil || out.KeepAlive != nil || len(out.Issues) != 1 {
				t.Fatal("malformed document produced declarations")
			}
		})
	}
}

func TestLaunchdParserBoundsAndCancellation(t *testing.T) {
	for name, data := range map[string][]byte{
		"file":  make([]byte, LaunchdMaxFileBytes+1),
		"depth": launchdDocument(launchdLabel() + `<key>Ignored</key>` + strings.Repeat(`<array>`, LaunchdMaxDepth) + `<string>private</string>` + strings.Repeat(`</array>`, LaunchdMaxDepth)),
		"token": launchdDocument(launchdLabel() + strings.Repeat(`<!--x-->`, LaunchdMaxTokens)),
	} {
		t.Run(name, func(t *testing.T) {
			out := DecodeLaunchdPlist(context.Background(), data)
			if out.Label != nil || !launchdHasIssue(out.Issues, "definition-"+name+"-limit") {
				t.Fatal("parser work bound ignored")
			}
		})
	}
	base := launchdDocument(launchdLabel())
	exact := make([]byte, LaunchdMaxFileBytes)
	copy(exact, base)
	for i := len(base); i < len(exact); i++ {
		exact[i] = ' '
	}
	if out := DecodeLaunchdPlist(context.Background(), exact); out.Label == nil || *out.Label != "synthetic.agent" || len(out.Issues) != 0 {
		t.Fatalf("exact LaunchdMaxFileBytes plist rejected: %+v", out)
	}
	for _, n := range []int{0, 1, 5, 20} {
		ctx := &launchdCancelContext{remaining: n}
		out := DecodeLaunchdPlist(ctx, launchdDocument(launchdLabel()+`<key>Ignored</key><array>`+strings.Repeat(`<string>value</string>`, 20)+`</array>`))
		if out.Label != nil || !launchdHasIssue(out.Issues, "definition-canceled") {
			t.Fatal("cancellation did not interrupt parser")
		}
	}
	out := DecodeLaunchdPlist(context.Background(), launchdDocument(`<key>Label</key><string>`+strings.Repeat("é", 128)+`</string>`))
	if out.Label == nil || len(out.Issues) != 0 {
		t.Fatal("byte-bound label rejected")
	}
	out = DecodeLaunchdPlist(context.Background(), launchdDocument(`<key>Label</key><string>`+strings.Repeat("é", 129)+`</string>`))
	if out.Label != nil || len(out.Issues) == 0 {
		t.Fatal("label byte limit ignored")
	}
	out = DecodeLaunchdPlist(context.Background(), launchdDocument(`<key>Label</key><string>literal&lt;tag&gt;&#10;text</string>`))
	if out.Label == nil || *out.Label != "literal<tag>\ntext" {
		t.Fatal("identity text was rewritten")
	}
}

type launchdCancelContext struct{ remaining int }

func (*launchdCancelContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (*launchdCancelContext) Done() <-chan struct{}       { return nil }
func (c *launchdCancelContext) Err() error {
	c.remaining--
	if c.remaining < 0 {
		return context.Canceled
	}
	return nil
}
func (*launchdCancelContext) Value(any) any { return nil }

func TestLaunchdLegacyProjectionAfterCandidateFoundation(t *testing.T) {
	// The new classifier remains unwired: all existing serialized declarations,
	// including the empty candidate issue, keep their original shape.
	for _, body := range []string{"", launchdLabel(), `<key>Ignored</key><dict/>`, launchdLabel() + `<key>RunAtLoad</key><true/>`} {
		out := DecodeLaunchdPlist(context.Background(), launchdDocument(body))
		encoded, _ := json.Marshal(out)
		if strings.Contains(string(encoded), "parseStatus") || strings.Contains(string(encoded), "fileName") {
			t.Fatal("schema 4 projection expanded")
		}
	}
}
