//go:build darwin && cgo

package adapters

import (
	"context"
	"errors"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

// This opt-in comparison shares the verified account/executable inspector, but
// independently parses a second pair of fixed read-only commands. Output is
// limited to fixed verdicts, context names, counts, grammar, version and costs.
func TestLiveLaunchdRuntimeObservation(t *testing.T) {
	if os.Getenv("AID_LIVE_LAUNCHD_RUNTIME") != "1" {
		t.Skip("set AID_LIVE_LAUNCHD_RUNTIME=1 for selected-label runtime and GUI override comparison")
	}
	version, _ := syscall.Sysctl("kern.osproductversion")
	if version == "" || len(version) > 32 || strings.Trim(version, "0123456789.") != "" {
		version = "unknown"
	}
	identity := model.NewIdentity("live-launchd-comparison", [32]byte{8})
	definitions := LaunchdDefinitionsSource(LaunchdDefinitionsConfig{Inspector: platform.NewDefinitionInspector(), Identity: identity})
	runner := collect.NewRunner()
	inspector := platform.NewSystemLaunchdRuntimeInspector(runner)
	at := time.Now().UTC()
	store := collect.NewStore(model.Host{ID: "live-launchd-comparison"}, "live", "comparison-instance", []collect.SourceSpec{definitions.Spec()}, at, nil)
	config := LaunchdRuntimeConfig{Identity: identity, CollectorInstance: "comparison-instance", Inspector: inspector, Selection: func(ctx context.Context, expectedScope string) collect.DefinitionSelection {
		return store.LaunchdSelection(ctx, func() time.Time { return time.Now().UTC() }, expectedScope)
	}}
	runtimeSource, disabledSource := LaunchdRuntimeSource(config), LaunchdDisabledSource(config)
	for round := 1; round <= 2; round++ {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		definitionResult := definitions.Collect(ctx)
		store.Apply("launchd-definitions", definitionResult, time.Now().UTC(), 0)
		selection := store.LaunchdSelection(ctx, func() time.Time { return time.Now().UTC() }, "")
		cancel()
		if definitionResult.Availability != model.OK || !definitionResult.Complete || !validLaunchdSelection(selection) || len(selection.Candidates) == 0 {
			t.Errorf("round=%d verdict=selected-definitions-unverified macos=%s candidates=%d", round, version, len(selection.Candidates))
			continue
		}
		for _, source := range []collect.Source{runtimeSource, disabledSource} {
			kind, domain := platform.LaunchdList, "caller"
			if source.Spec().ID == "launchd-disabled" {
				kind, domain = platform.LaunchdDisabled, "gui"
			}
			ctx, cancel = context.WithTimeout(context.Background(), 4*time.Second)
			cpuBefore, haveCPU := definitionReferenceCPU()
			start := time.Now()
			product := source.Collect(ctx)
			wall := time.Since(start)
			cpuAfter, haveAfter := definitionReferenceCPU()
			cpu := "unknown"
			if haveCPU && haveAfter && cpuAfter >= cpuBefore {
				cpu = (cpuAfter - cpuBefore).Round(time.Microsecond).String()
			}
			cancel()
			if product.Availability != model.OK || !product.Complete {
				t.Errorf("round=%d verdict=source-unverified macos=%s context=%s complete=false product-wall=%s product-cpu=%s", round, version, domain, wall.Round(time.Microsecond), cpu)
				continue
			}
			ctx, cancel = context.WithTimeout(context.Background(), 4*time.Second)
			uid := inspector.VerifiedUID(ctx)
			reference := inspector.Read(ctx, kind, uid.UID)
			cancel()
			if uid.Availability != model.OK || reference.Availability != model.OK || reference.UID != uid.UID {
				t.Errorf("round=%d verdict=reference-unverified context=%s", round, domain)
				continue
			}
			matches := true
			grammar := "list"
			expected := map[string]bool{}
			for _, candidate := range selection.Candidates {
				expected[candidate.Label] = true
			}
			seen := map[string]bool{}
			if kind == platform.LaunchdList && len(product.LaunchdRuntime) != len(expected) {
				matches = false
			}
			if kind == platform.LaunchdDisabled && len(product.LaunchdDisabled) != len(expected) {
				matches = false
			}
			if kind == platform.LaunchdList {
				rows, err := independentLaunchdList(reference.Answer)
				if err != nil {
					matches = false
				} else {
					for _, row := range product.LaunchdRuntime {
						fact, listed := rows[row.Label]
						if !expected[row.Label] || seen[row.Label] || row.Context != "caller" || product.ObservationScopeID == nil || row.ScopeID != *product.ObservationScopeID {
							matches = false
							break
						}
						seen[row.Label] = true
						if row.UID != uid.UID || row.Listed == nil || *row.Listed != listed || row.SelectionScopeID != *selection.State.ObservationScopeID || row.SelectionGeneration != selection.State.ObservationGeneration {
							matches = false
							break
						}
						if listed && (!reflect.DeepEqual(row.PID, fact.PID) || row.LastExit == nil || *row.LastExit != fact.LastExit) {
							matches = false
							break
						}
					}
				}
			} else {
				rows, format, err := independentLaunchdDisabled(reference.Answer)
				grammar = format
				if err != nil {
					matches = false
				} else {
					for _, row := range product.LaunchdDisabled {
						if !expected[row.Label] || seen[row.Label] || row.Context != "gui" || product.ObservationScopeID == nil || row.ScopeID != *product.ObservationScopeID {
							matches = false
							break
						}
						seen[row.Label] = true
						want := "not-reported"
						if disabled, ok := rows[row.Label]; ok {
							want = "enabled"
							if disabled {
								want = "disabled"
							}
						}
						if row.UID != uid.UID || row.OverrideState != want || row.SelectionScopeID != *selection.State.ObservationScopeID || row.SelectionGeneration != selection.State.ObservationGeneration {
							matches = false
							break
						}
					}
				}
			}
			if !matches {
				t.Errorf("round=%d verdict=different-or-format-unverified macos=%s context=%s", round, version, domain)
				continue
			}

			if kind == platform.LaunchdList {
				listedPID, listedNoPID, notListed, negativeExit := 0, 0, 0, 0
				for _, row := range product.LaunchdRuntime {
					if *row.Listed {
						if row.PID != nil {
							listedPID++
						} else {
							listedNoPID++
						}
					} else {
						notListed++
					}
					if row.LastExit != nil && *row.LastExit < 0 {
						negativeExit++
					}
				}
				t.Logf("round=%d verdict=equal-with-shared-inspector macos=%s context=caller selected=%d listed-pid=%d listed-no-pid=%d not-listed=%d negative-exit=%d grammar=list complete=true product-wall=%s product-cpu=%s", round, version, len(expected), listedPID, listedNoPID, notListed, negativeExit, wall.Round(time.Microsecond), cpu)
			} else {
				enabled, disabled, notReported := 0, 0, 0
				for _, row := range product.LaunchdDisabled {
					switch row.OverrideState {
					case "enabled":
						enabled++
					case "disabled":
						disabled++
					case "not-reported":
						notReported++
					}
				}
				t.Logf("round=%d verdict=equal-with-shared-inspector macos=%s context=gui selected=%d enabled=%d disabled=%d not-reported=%d grammar=%s complete=true product-wall=%s product-cpu=%s", round, version, len(expected), enabled, disabled, notReported, grammar, wall.Round(time.Microsecond), cpu)
			}
		}
	}
}

var errRuntimeReference = errors.New("runtime reference format unavailable")

func independentLaunchdList(answer collect.CommandResult) (map[string]LaunchdListRow, error) {
	if answer.ExitCode != 0 || answer.Code != "" || len(answer.Stderr) > 0 || len(answer.Stdout) > collect.MaxStdout || !utf8.Valid(answer.Stdout) {
		return nil, errRuntimeReference
	}
	lines := strings.Split(strings.TrimSuffix(string(answer.Stdout), "\n"), "\n")
	if len(lines) == 0 || len(lines) > 4097 || strings.Join(strings.Fields(lines[0]), " ") != "PID Status Label" {
		return nil, errRuntimeReference
	}
	out := map[string]LaunchdListRow{}
	for _, line := range lines[1:] {
		line = strings.TrimSuffix(line, "\r")
		if len(line) > 4096 {
			return nil, errRuntimeReference
		}
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 || fields[2] == "" || len(fields[2]) > 256 {
			return nil, errRuntimeReference
		}
		if _, duplicate := out[fields[2]]; duplicate {
			return nil, errRuntimeReference
		}
		exit, err := strconv.ParseInt(fields[1], 10, 32)
		if err != nil {
			return nil, errRuntimeReference
		}
		var pid *int
		if fields[0] != "-" {
			value, err := strconv.ParseInt(fields[0], 10, 32)
			if err != nil || value <= 0 {
				return nil, errRuntimeReference
			}
			pid = model.Pointer(int(value))
		}
		out[fields[2]] = LaunchdListRow{Label: fields[2], PID: pid, LastExit: int32(exit)}
	}
	return out, nil
}

var referenceDisabledRow = regexp.MustCompile(`^\s*("(?:[^"\\]|\\["\\nrt])*")\s*=>\s*(enabled|disabled|true|false),?\s*$`)

func independentLaunchdDisabled(answer collect.CommandResult) (map[string]bool, string, error) {
	if answer.ExitCode != 0 || answer.Code != "" || len(answer.Stderr) > 0 || len(answer.Stdout) > collect.MaxStdout || !utf8.Valid(answer.Stdout) {
		return nil, "unknown", errRuntimeReference
	}
	lines := strings.Split(strings.TrimSpace(string(answer.Stdout)), "\n")
	if len(lines) < 2 || len(lines) > 4098 || strings.TrimSpace(lines[0]) != "disabled services = {" || strings.TrimSpace(lines[len(lines)-1]) != "}" {
		return nil, "unknown", errRuntimeReference
	}
	out := map[string]bool{}
	grammar := "empty"
	for _, line := range lines[1 : len(lines)-1] {
		if len(line) > 4096 {
			return nil, "unknown", errRuntimeReference
		}
		parts := referenceDisabledRow.FindStringSubmatch(line)
		if parts == nil {
			return nil, "unknown", errRuntimeReference
		}
		label, err := strconv.Unquote(parts[1])
		if err != nil || label == "" || len(label) > 256 {
			return nil, "unknown", errRuntimeReference
		}
		if _, dup := out[label]; dup {
			return nil, "unknown", errRuntimeReference
		}
		current := "words"
		if parts[2] == "true" || parts[2] == "false" {
			current = "boolean"
		}
		if grammar != "empty" && grammar != current {
			return nil, "unknown", errRuntimeReference
		}
		grammar = current
		out[label] = parts[2] == "disabled" || parts[2] == "true"
	}
	return out, grammar, nil
}
func TestIndependentRuntimeReferenceSyntheticTuplesAndEmptyDictionary(t *testing.T) {
	list, err := independentLaunchdList(authoredLaunchdAnswer("PID\tStatus\tLabel\n-\t-9\tknown\n8\t0\trunning\n"))
	if err != nil || list["known"].PID != nil || list["known"].LastExit != -9 || *list["running"].PID != 8 {
		t.Fatal("independent runtime projection invalid")
	}
	if _, err := independentLaunchdList(authoredLaunchdAnswer("PID\tStatus\tLabel\n8 0 ambiguous label\n")); err == nil {
		t.Fatal("ambiguous reference spacing accepted")
	}
	for _, pair := range [][3]string{{"enabled", "disabled", "words"}, {"false", "true", "boolean"}} {
		disabled, grammar, err := independentLaunchdDisabled(authoredLaunchdAnswer("disabled services = {\n\"enabled\" => " + pair[0] + "\n\"disabled\" => " + pair[1] + "\n}\n"))
		if err != nil || grammar != pair[2] || disabled["enabled"] || !disabled["disabled"] {
			t.Fatal("independent override projection invalid")
		}
	}
	if _, _, err := independentLaunchdDisabled(authoredLaunchdAnswer("disabled services = {\n\"one\" => enabled\n\"two\" => true\n}\n")); err == nil {
		t.Fatal("mixed reference grammar accepted")
	}
	declaration, err := independentDefinitionXML(context.Background(), launchdDocument(""))
	if err != nil || declaration.Label != nil || len(declaration.Issues) != 0 {
		t.Fatal("independent empty dictionary classification invalid")
	}
}
