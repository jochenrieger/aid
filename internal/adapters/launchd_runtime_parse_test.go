package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"reflect"
	"strings"
	"testing"
)

func authoredLaunchdAnswer(text string) collect.CommandResult {
	return collect.CommandResult{Stdout: []byte(text)}
}
func TestLaunchdListDocumentedTupleAndExactLabels(t *testing.T) {
	out := ParseLaunchdList(context.Background(), authoredLaunchdAnswer("PID\tStatus\tLabel\n12\t0\tsynthetic.running\n-\t-15\tsynthetic.idle\n-\t78\tsynthetic.exconfig\n2147483647\t-2147483648\tliteral<name>\u202e\n-\t2147483647\t label with spaces \n"))
	if out.Availability != model.OK || !out.Complete || len(out.Rows) != 5 || len(out.Issues) != 0 {
		t.Fatal("documented tuple rejected")
	}
	if out.Rows[0].PID == nil || *out.Rows[0].PID != 12 || out.Rows[1].PID != nil || out.Rows[1].LastExit != -15 || out.Rows[2].PID != nil || out.Rows[2].LastExit != 78 || out.Rows[3].LastExit != -2147483648 || out.Rows[4].Label != " label with spaces " {
		t.Fatal("PID, signal, exit 78 or literal label changed")
	}
	for _, text := range []string{"PID\tStatus\tLabel\r\n-\t0\tsynthetic.idle\r\n", "PID\tStatus\tLabel\n"} {
		value := ParseLaunchdList(context.Background(), authoredLaunchdAnswer(text))
		if value.Availability != model.OK || !value.Complete {
			t.Fatal("recognized line ending/empty list rejected")
		}
	}
}

func TestLaunchdListRejectsAmbiguousSpaceColumnsWithoutChangingLabels(t *testing.T) {
	for _, line := range []string{"12 0 synthetic.running", "12 0  synthetic.running", "12 0\u00a0synthetic.running", " 12 0 synthetic.running", "12 0 synthetic.running "} {
		out := ParseLaunchdList(context.Background(), authoredLaunchdAnswer("PID\tStatus\tLabel\n"+line+"\n"))
		if out.Availability != model.Partial || out.Complete || len(out.Rows) != 0 {
			t.Fatal("ambiguous spacing supplied a guessed label or complete absence")
		}
	}
	out := ParseLaunchdList(context.Background(), authoredLaunchdAnswer("PID\tStatus\tLabel\n12\t0\t synthetic.running\n12 0  synthetic.running\n"))
	if out.Availability != model.Partial || out.Complete || len(out.Rows) != 1 || out.Rows[0].Label != " synthetic.running" {
		t.Fatal("exact leading-space label changed or ambiguous alias was fabricated")
	}
}
func TestLaunchdListMalformedDuplicatesNeverSupplyCompleteNegatives(t *testing.T) {
	for _, bad := range []string{"0\t0\tsynthetic.bad", "-1\t0\tsynthetic.bad", "2147483648\t0\tsynthetic.bad", "1\t2147483648\tsynthetic.bad", "1\t-2147483649\tsynthetic.bad", "+1\t0\tsynthetic.bad", "1\t1.5\tsynthetic.bad", "1\t0\t", "1\t0\t" + strings.Repeat("é", 129), "1 0 ambiguous label", "1 0 padded-label "} {
		out := ParseLaunchdList(context.Background(), authoredLaunchdAnswer("PID\tStatus\tLabel\n-\t0\tsynthetic.good\n"+bad+"\n"))
		if out.Availability != model.Partial || out.Complete || len(out.Rows) != 1 || out.Rows[0].Label != "synthetic.good" {
			t.Fatal("malformed row guessed or valid positive lost")
		}
	}
	for _, rows := range []string{"1\t0\tsynthetic.duplicate\n2\t0\tsynthetic.duplicate\n", "1\t0\tsynthetic.duplicate\nbad\t0\tsynthetic.duplicate\n", "bad\t0\tsynthetic.duplicate\n1\t0\tsynthetic.duplicate\n"} {
		out := ParseLaunchdList(context.Background(), authoredLaunchdAnswer("PID\tStatus\tLabel\n"+rows+"-\t0\tsynthetic.good\n"))
		if out.Availability != model.Partial || len(out.Rows) != 1 || out.Rows[0].Label != "synthetic.good" {
			t.Fatal("ambiguous candidate arbitrarily selected")
		}
	}
}
func TestLaunchdDisabledObservedAndBooleanGrammars(t *testing.T) {
	for _, pair := range [][3]string{{"enabled", "disabled", "words"}, {"false", "true", "boolean"}} {
		out := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer("disabled services = {\n\t\"synthetic.enabled\" => "+pair[0]+"\n\t\"synthetic.disabled\" => "+pair[1]+",\n\t\"literal => \\\"quoted\\\"\\nname\" => "+pair[1]+"\n}\n"))
		if out.Availability != model.OK || !out.Complete || out.Grammar != pair[2] || len(out.Rows) != 3 || out.Rows[0].Disabled || !out.Rows[1].Disabled || out.Rows[2].Label != "literal => \"quoted\"\nname" {
			t.Fatal("explicit override semantics changed")
		}
	}
	out := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer("disabled services = {\n}"))
	if out.Availability != model.OK || !out.Complete || out.Grammar != "empty" || len(out.Rows) != 0 {
		t.Fatal("complete empty dictionary rejected")
	}
}

func TestLaunchdDisabledJSONEscapesAndSurrogates(t *testing.T) {
	input := "disabled services = {\n\t\"synthetic\\/slash\" => disabled\n\t\"synthetic.\\uD83D\\uDE00\" => enabled\n}\n"
	out := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer(input))
	if out.Availability != model.OK || !out.Complete || len(out.Rows) != 2 || out.Rows[0].Label != "synthetic/slash" || !out.Rows[0].Disabled || out.Rows[1].Label != "synthetic.\U0001F600" || out.Rows[1].Disabled {
		t.Fatalf("valid JSON escapes were not decoded cleanly: %+v", out)
	}
	for _, bad := range []string{`"\uD800"`, `"\uDC00"`, `"\uD83D\u0041"`, `"\uD83D"`} {
		partial := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer("disabled services = {\n\"synthetic.good\" => enabled\n"+bad+" => disabled\n}\n"))
		if partial.Availability != model.Partial || partial.Complete || len(partial.Rows) != 1 || partial.Rows[0].Label != "synthetic.good" {
			t.Fatalf("unpaired surrogate %s was accepted: %+v", bad, partial)
		}
	}
}
func TestLaunchdDisabledBoundedOuterPadding(t *testing.T) {
	body := "disabled services = {\n\"synthetic.exact\" => disabled\n}\n"
	for _, input := range []string{body + "\n", "\n" + body, " \t\n" + body + "\t \n"} {
		result := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer(input))
		if result.Availability != model.OK || !result.Complete || len(result.Rows) != 1 || result.Rows[0].Label != "synthetic.exact" || !result.Rows[0].Disabled {
			t.Fatal("outer dictionary padding rejected or changed exact facts")
		}
	}
	partial := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer(strings.Replace(body, "=> disabled\n", "=> disabled\n\n", 1)))
	if partial.Availability != model.Partial || partial.Complete || len(partial.Rows) != 1 {
		t.Fatal("interior blank entry established complete coverage")
	}
	for _, input := range []string{" \n\t\n", "\x00\n" + body, body + "unexpected\n", strings.Repeat("\n", LaunchdMaxRuntimeRows+3) + body} {
		result := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer(input))
		if result.Availability != model.Unavailable || result.Complete || len(result.Rows) != 0 {
			t.Fatal("invalid or excessive envelope padding accepted")
		}
	}
}

func TestLaunchdDisabledUnknownDuplicateAndMixedTokens(t *testing.T) {
	for _, row := range []string{`"synthetic.bad" => maybe`, `"synthetic.bad" => "disabled"`, `synthetic.bad => disabled`, `"synthetic.bad" -> disabled`, `"synthetic.bad" => disabled extra`, `"\x41" => disabled`, `"\uD800" => disabled`, `"" => disabled`, `"` + strings.Repeat("é", 129) + `" => disabled`} {
		out := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer("disabled services = {\n\"synthetic.good\" => disabled\n"+row+"\n}\n"))
		if out.Availability != model.Partial || out.Complete || len(out.Rows) != 1 || out.Rows[0].Label != "synthetic.good" {
			t.Fatal("unknown override guessed or valid positive lost")
		}
	}
	for _, rows := range []string{"\"synthetic.duplicate\" => disabled\n\"synthetic.duplicate\" => enabled", "\"synthetic.duplicate\" => disabled\n\"synthetic.duplicate\" => maybe"} {
		out := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer("disabled services = {\n"+rows+"\n}\n"))
		if out.Availability != model.Partial || len(out.Rows) != 0 {
			t.Fatal("duplicate override chosen")
		}
	}
	out := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer("disabled services = {\n\"synthetic.first\" => enabled\n\"synthetic.second\" => true\n}\n"))
	if out.Availability != model.Unavailable || len(out.Rows) != 0 {
		t.Fatal("mixed grammar accepted")
	}
}
func TestLaunchdRuntimeStreamsFailClosedAndDoNotRetainPrivateFailures(t *testing.T) {
	for _, text := range []string{"", "PID\tStatus\tLabel", "wrong header\n", "PID\tStatus\tLabel\n-\t0\tsynthetic.truncated", "PID\tStatus\tLabel\n\xff\n"} {
		if out := ParseLaunchdList(context.Background(), authoredLaunchdAnswer(text)); out.Availability != model.Unavailable || len(out.Rows) != 0 {
			t.Fatal("invalid list established inventory")
		}
	}
	for _, text := range []string{"", "disabled services = {", "{}\n", "wrong = {\n}\n", "disabled services = {\n}\ntrailing", "disabled services = {\n\xff\n}\n"} {
		if out := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer(text)); out.Availability != model.Unavailable || len(out.Rows) != 0 {
			t.Fatal("invalid envelope established overrides")
		}
	}
	list := authoredLaunchdAnswer("PID\tStatus\tLabel\n-\t0\tsynthetic.good\n")
	disabled := authoredLaunchdAnswer("disabled services = {\n\"synthetic.good\" => enabled\n}\n")
	for _, mutate := range []func(*collect.CommandResult){func(r *collect.CommandResult) { r.Code = "private-command-error" }, func(r *collect.CommandResult) { r.ExitCode = 1 }, func(r *collect.CommandResult) { r.Stdout = make([]byte, collect.MaxStdout+1) }, func(r *collect.CommandResult) { r.Stderr = make([]byte, collect.MaxStderr+1) }} {
		a, b := list, disabled
		mutate(&a)
		mutate(&b)
		left, right := ParseLaunchdList(context.Background(), a), ParseLaunchdDisabled(context.Background(), b)
		if left.Availability != model.Unavailable || right.Availability != model.Unavailable || len(left.Rows)+len(right.Rows) != 0 {
			t.Fatal("command failure established observations")
		}
		encoded, _ := json.Marshal([]any{left, right})
		if strings.Contains(string(encoded), "private-command-error") {
			t.Fatal("private runner reason escaped")
		}
	}
	list.Stderr = []byte("private warning")
	disabled.Stderr = list.Stderr
	if a, b := ParseLaunchdList(context.Background(), list), ParseLaunchdDisabled(context.Background(), disabled); a.Availability != model.Partial || b.Availability != model.Partial || a.Complete || b.Complete {
		t.Fatal("stderr did not demote coverage")
	}
}
func TestLaunchdRuntimeRowLineLabelBoundsAndCancellation(t *testing.T) {
	var list, disabled strings.Builder
	list.WriteString("PID\tStatus\tLabel\n")
	disabled.WriteString("disabled services = {\n")
	for i := 0; i < LaunchdMaxRuntimeRows; i++ {
		fmt.Fprintf(&list, "-\t0\tsynthetic.%d\n", i)
		fmt.Fprintf(&disabled, "\"synthetic.%d\" => disabled\n", i)
	}
	if out := ParseLaunchdList(context.Background(), authoredLaunchdAnswer(list.String())); out.Availability != model.OK || len(out.Rows) != LaunchdMaxRuntimeRows {
		t.Fatal("maximum list rejected")
	}
	if out := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer(disabled.String()+"}\n")); out.Availability != model.OK || len(out.Rows) != LaunchdMaxRuntimeRows {
		t.Fatal("maximum overrides rejected")
	}
	list.WriteString("-\t0\toverflow\n")
	disabled.WriteString("\"overflow\" => disabled\n")
	if out := ParseLaunchdList(context.Background(), authoredLaunchdAnswer(list.String())); out.Availability != model.Unavailable || len(out.Rows) != 0 {
		t.Fatal("row overflow accepted")
	}
	if out := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer(disabled.String()+"}\n")); out.Availability != model.Unavailable || len(out.Rows) != 0 {
		t.Fatal("override overflow accepted")
	}
	for _, count := range []int{LaunchdMaxRuntimeLine, LaunchdMaxRuntimeLine + 1} {
		a := ParseLaunchdList(context.Background(), authoredLaunchdAnswer("PID\tStatus\tLabel\n"+strings.Repeat("x", count)+"\n"))
		b := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer("disabled services = {\n"+strings.Repeat("x", count)+"\n}\n"))
		want := model.Partial
		if count > LaunchdMaxRuntimeLine {
			want = model.Unavailable
		}
		if a.Availability != want || b.Availability != want {
			t.Fatal("line byte bound changed")
		}
	}
	label := strings.Repeat("é", 128)
	if out := ParseLaunchdList(context.Background(), authoredLaunchdAnswer("PID\tStatus\tLabel\n-\t0\t"+label+"\n")); out.Availability != model.OK || out.Rows[0].Label != label {
		t.Fatal("maximum exact label rejected")
	}
	if out := ParseLaunchdDisabled(context.Background(), authoredLaunchdAnswer("disabled services = {\n\""+label+"\" => enabled\n}\n")); out.Availability != model.OK || out.Rows[0].Label != label {
		t.Fatal("maximum override label rejected")
	}
	for _, n := range []int{0, 3, 20, 200} {
		ctx := &launchdCancelContext{remaining: n}
		a := ParseLaunchdList(ctx, authoredLaunchdAnswer(list.String()))
		if a.Availability != model.Unavailable || len(a.Rows) != 0 || !reflect.DeepEqual(a.Issues, []string{"launchd-runtime-canceled"}) {
			t.Fatal("list cancellation accepted records")
		}
		ctx = &launchdCancelContext{remaining: n}
		b := ParseLaunchdDisabled(ctx, authoredLaunchdAnswer(disabled.String()+"}\n"))
		if b.Availability != model.Unavailable || len(b.Rows) != 0 {
			t.Fatal("override cancellation accepted records")
		}
	}
}

func TestLaunchdRuntimeInputDetachmentAndAmbiguousLineEndings(t *testing.T) {
	answer := authoredLaunchdAnswer("PID\tStatus\tLabel\n-\t0\tsynthetic.exact\n")
	out := ParseLaunchdList(context.Background(), answer)
	for i := range answer.Stdout {
		answer.Stdout[i] = 'X'
	}
	if out.Rows[0].Label != "synthetic.exact" {
		t.Fatal("list identity aliases stdout")
	}
	for _, text := range []string{"PID\tStatus\tLabel\n-\t0\tsynthetic.exact\r\n", "PID\tStatus\tLabel\r\n-\t0\tsynthetic.exact\n"} {
		if value := ParseLaunchdList(context.Background(), authoredLaunchdAnswer(text)); value.Availability != model.Unavailable || len(value.Rows) != 0 {
			t.Fatal("mixed line endings changed label identity")
		}
	}
	answer = authoredLaunchdAnswer("disabled services = {\n\"synthetic.exact\" => enabled\n}\n")
	disabled := ParseLaunchdDisabled(context.Background(), answer)
	for i := range answer.Stdout {
		answer.Stdout[i] = 'X'
	}
	if disabled.Rows[0].Label != "synthetic.exact" {
		t.Fatal("override identity aliases stdout")
	}
}
