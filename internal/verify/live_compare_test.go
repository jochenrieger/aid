package verify

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

// shape describes how two field values differ without printing either.
func shape(cached, reference any) string {
	describe := func(value any) string {
		text, ok := value.(string)
		if !ok {
			return fmt.Sprintf("%T", value)
		}
		ascii := true
		for i := 0; i < len(text); i++ {
			if text[i] >= 0x80 {
				ascii = false
			}
		}
		return fmt.Sprintf("text(len=%d ascii=%v backslash=%v replacement=%v paren=%v leading-space=%v)", len(text), ascii, strings.Contains(text, "\\"), strings.ContainsRune(text, '�'), strings.HasPrefix(text, "("), strings.HasPrefix(text, " "))
	}
	relation := ""
	if a, ok := cached.(string); ok {
		if b, ok := reference.(string); ok {
			switch {
			case strings.HasPrefix(a, b):
				relation = " product-extends-reference"
			case strings.HasPrefix(b, a):
				relation = " reference-extends-product"
			case strings.HasSuffix(a, b) || strings.HasSuffix(b, a):
				relation = " shared-suffix"
			default:
				relation = " unrelated"
			}
		}
	}
	return "product=" + describe(cached) + " reference=" + describe(reference) + relation + fmt.Sprintf(" reference-defunct=%v", reference == "<defunct>")
}

// Only this fixed vocabulary enters the live probe. Unknown provenance is
// classified without logging its process-controlled or future source value.
func labelProvenanceShape(provenance string) string {
	switch provenance {
	case "kernel-command-name":
		return "product-label-provenance=kernel-command-name"
	case "process-argv0":
		return "product-label-provenance=process-argv0"
	case "kernel-process-state":
		return "product-label-provenance=kernel-process-state"
	default:
		return "product-label-provenance=other"
	}
}

// Opt-in host scan: AID_LIVE_COMPARE=<rounds>, at least two. Each round scans with the
// production source, the command reference and the production source again.
// A difference counts as persistent only when both production scans show it.
// The test fails on an unavailable or incomplete side and on any persistent
// difference. The one exception is a record only the reference saw in a single
// round: that is a process that lived between the two production scans. The
// same record missing from the product in two rounds fails. Output holds
// counts, categories, field names and value shapes only.
func TestLiveNativeSourceAgainstCommandReference(t *testing.T) {
	rounds, err := strconv.Atoi(os.Getenv("AID_LIVE_COMPARE"))
	// Two rounds are the minimum: a record only the reference saw is forgiven
	// once per key and fails when it recurs.
	if err != nil || rounds < 2 || rounds > 20 {
		t.Skip("set AID_LIVE_COMPARE to a round count between 2 and 20")
	}
	var key [32]byte
	if _, err = rand.Read(key[:]); err != nil {
		t.Fatal(err)
	}
	host := model.Host{ID: "live-compare"}
	product := platform.NativeSource(platform.Config{Inspector: platform.SystemInspector(), Identity: model.NewIdentity(host.ID, key), Host: host})
	runner := collect.NewRunner()
	key[0] ^= 1
	reference := platform.CommandSource(platform.Config{Runner: runner, Identity: model.NewIdentity(host.ID, key), Host: host})
	if product.Spec().Disabled != "" || reference.Spec().Disabled != "" {
		t.Fatal("source unavailable", product.Spec().Reason, reference.Spec().Reason)
	}
	publish := func(result collect.Result) model.Snapshot {
		store := collect.NewStore(host, "live", "live-compare", []collect.SourceSpec{product.Spec()}, result.ObservedAt, nil)
		store.Apply("native", result, result.ObservedAt, 0)
		return store.Snapshot()
	}
	persistent := map[string]int{}
	shapes := map[string]int{}
	referenceOnly := map[string]int{}
	for round := 1; round <= rounds; round++ {
		before := product.Collect(context.Background())
		commands := runner.Metrics()
		started := time.Now()
		expected := reference.Collect(context.Background())
		referenceWall := time.Since(started)
		spent := runner.Metrics()
		after := product.Collect(context.Background())
		if before.Availability != model.OK || !before.Complete || after.Availability != model.OK || !after.Complete || expected.Availability != model.OK || !expected.Complete {
			t.Errorf("round %d: a side was not complete: product %s/%v and %s/%v, reference %s/%v", round, before.Availability, before.Complete, after.Availability, after.Complete, expected.Availability, expected.Complete)
		}
		first, second := compare(publish(before), "native", expected), compare(publish(after), "native", expected)
		inSecond := map[string]bool{}
		for _, diff := range second.differences {
			inSecond[diff.key+"|"+diff.report.Category+"|"+strings.Join(diff.report.Fields, ",")] = true
		}
		productRows, referenceRows := map[string]record{}, map[string]record{}
		for _, row := range records(publish(before), "native") {
			productRows[row.key] = row
		}
		for _, row := range records(resultSnapshot(expected), "native") {
			referenceRows[row.key] = row
		}
		kept := 0
		for _, diff := range first.differences {
			signature := diff.report.Entity + " " + diff.report.Category + " [" + strings.Join(diff.report.Fields, ",") + "]"
			if !inSecond[diff.key+"|"+diff.report.Category+"|"+strings.Join(diff.report.Fields, ",")] {
				continue
			}
			kept++
			persistent[signature]++
			if diff.report.Category != "reference-only" {
				t.Errorf("round %d: persistent difference: %s", round, signature)
			} else if referenceOnly[diff.key]++; referenceOnly[diff.key] > 1 {
				t.Errorf("round %d: the product misses a record the reference keeps reporting: %s", round, signature)
			}
			if diff.report.Category == "field-mismatch" {
				for _, field := range diff.report.Fields {
					shapes[diff.report.Entity+" "+field+": "+shape(productRows[diff.key].fields[field], referenceRows[diff.key].fields[field])]++
					if field == "display-label" && productRows[diff.key].process != nil {
						shapes[labelProvenanceShape(productRows[diff.key].process.DisplayLabelProvenance)]++
					}
				}
			}
		}
		t.Logf("round %d: product %s complete=%v records=%d; reference %s complete=%v records=%d wall=%s child-cpu=%s; matched=%d/%d equivalences=%v differences first=%d second=%d persistent=%d", round, before.Availability, before.Complete, first.check.CachedRecords, expected.Availability, expected.Complete, first.check.ReferenceRecords, referenceWall.Round(time.Millisecond), (spent.UserCPU + spent.SystemCPU - commands.UserCPU - commands.SystemCPU).Round(time.Millisecond), first.check.MatchedRecords, second.check.MatchedRecords, first.check.Equivalences, len(first.differences), len(second.differences), kept)
		if round < rounds {
			time.Sleep(2 * time.Second)
		}
	}
	report := func(title string, counts map[string]int) {
		keys := []string{}
		for key := range counts {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			t.Logf("%s x%d: %s", title, counts[key], key)
		}
	}
	report("persistent", persistent)
	report("shape", shapes)
}
