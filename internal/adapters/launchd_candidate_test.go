package adapters

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestLaunchdCandidateEmptyDictionaryIsNotAnInvalidJob(t *testing.T) {
	for _, data := range [][]byte{launchdDocument(""), []byte(`<plist version="1.0"><dict/></plist>`), launchdDocument(`<!-- harmless -->`)} {
		out := DecodeLaunchdCandidate(context.Background(), data)
		if out.ParseStatus != "empty-dictionary" || out.Declaration.Label != nil || len(out.Declaration.Issues) != 0 {
			t.Fatal("empty candidate became invalid job")
		}
		old := DecodeLaunchdPlist(context.Background(), data)
		if !reflect.DeepEqual(old.Issues, []string{"definition-label-invalid"}) {
			t.Fatal("legacy declaration changed")
		}
	}
	out := DecodeLaunchdCandidate(context.Background(), launchdDocument(`<key>Ignored</key><dict/>`))
	if out.ParseStatus != "parsed" || !launchdHasIssue(out.Declaration.Issues, "definition-label-invalid") {
		t.Fatal("nonempty dictionary classified empty")
	}
	out = DecodeLaunchdCandidate(context.Background(), launchdDocument(launchdLabel()+`<key>Disabled</key><string>wrong</string>`))
	if out.ParseStatus != "parsed" || out.Declaration.Label == nil || !launchdHasIssue(out.Declaration.Issues, "definition-disabled-invalid") {
		t.Fatal("typed partial declaration lost")
	}
}
func TestLaunchdCandidateUnparsedBoundsCancellationAndPrivacy(t *testing.T) {
	for _, data := range [][]byte{nil, []byte("bplist00authored"), []byte(`<plist><dict>`), launchdDocument(launchdLabel() + launchdLabel()), make([]byte, LaunchdMaxFileBytes+1), launchdDocument(strings.Repeat(`<!--x-->`, LaunchdMaxTokens)), launchdDocument(`<key>Ignored</key>` + strings.Repeat(`<array>`, LaunchdMaxDepth) + `<string>x</string>` + strings.Repeat(`</array>`, LaunchdMaxDepth))} {
		out := DecodeLaunchdCandidate(context.Background(), data)
		if out.ParseStatus != "unparsed" || out.Declaration.Label != nil || len(out.Declaration.Issues) != 1 {
			t.Fatal("unparsed data yielded job")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if out := DecodeLaunchdCandidate(ctx, launchdDocument("")); out.ParseStatus != "unparsed" || !launchdHasIssue(out.Declaration.Issues, "definition-canceled") {
		t.Fatal("canceled decode accepted")
	}
	out := DecodeLaunchdCandidate(context.Background(), launchdDocument(launchdLabel()+`<key>EnvironmentVariables</key><dict><key>PRIVATE</key><string>private-sensitive</string></dict><key>ProgramArguments</key><array><string>/private-authored-path</string></array>`))
	encoded, _ := json.Marshal(out)
	if strings.Contains(string(encoded), "private-") || strings.Contains(string(encoded), "PRIVATE") {
		t.Fatal("candidate retained omitted values")
	}
}
func TestLaunchdBasenameEvidenceBoundsAndLiteralIdentity(t *testing.T) {
	for _, name := range []string{"synthetic.plist", "literal<tag>\n\u202e.plist", strings.Repeat("x", 249) + ".plist", ".plist"} {
		value, ok := LaunchdFileName(name)
		if !ok || value == nil || *value != name {
			t.Fatal("bounded basename changed")
		}
	}
	for _, name := range []string{"", ".", "..", "/synthetic.plist", "nested/synthetic.plist", "nested\\synthetic.plist", "bad\x00.plist", "invalid\xff.plist", "wrong.txt", strings.Repeat("x", 250) + ".plist", strings.Repeat("é", 125) + "x.plist"} {
		value, ok := LaunchdFileName(name)
		if ok || value != nil {
			t.Fatal("invalid evidence accepted")
		}
	}
}

func TestLaunchdEmptyDictionaryDoesNotValidateInvalidBasename(t *testing.T) {
	// Delivery keeps the empty-dictionary classification but must separately add
	// definition-filename-invalid and mark its source partial. A null basename
	// never acquires an invented label or a raw fallback path.
	name, valid := LaunchdFileName("nested/authored.plist")
	out := DecodeLaunchdCandidate(context.Background(), launchdDocument(""))
	if valid || name != nil || out.ParseStatus != "empty-dictionary" || out.Declaration.Label != nil || len(out.Declaration.Issues) != 0 {
		t.Fatal("byte classification accepted invalid filename evidence")
	}
}
