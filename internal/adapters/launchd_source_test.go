package adapters

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/platform"
)

type authoredDefinitionInspection func(context.Context) platform.DefinitionInspection

func (f authoredDefinitionInspection) InspectDefinitions(ctx context.Context) platform.DefinitionInspection {
	return f(ctx)
}
func authoredDefinitionScope(home, dir uint64) *platform.DefinitionScope {
	return &platform.DefinitionScope{UID: 501, Home: "/private-authored-home", HomeDevice: 1, HomeInode: home, DirectoryDevice: 1, DirectoryInode: dir}
}
func authoredDefinitionRead(scope *platform.DefinitionScope, entries ...platform.RawDefinitionEntry) platform.DefinitionInspection {
	return platform.DefinitionInspection{Availability: model.OK, Complete: true, Scope: scope, Entries: entries}
}
func authoredDefinitionEntry(name, body string) platform.RawDefinitionEntry {
	return platform.RawDefinitionEntry{RelativeName: name, Data: launchdDocument(body), Present: model.Pointer(true)}
}
func authoredDefinitionsSource(out *platform.DefinitionInspection) collect.Source {
	return LaunchdDefinitionsSource(LaunchdDefinitionsConfig{Identity: model.NewIdentity("synthetic-host", [32]byte{1}), Inspector: authoredDefinitionInspection(func(context.Context) platform.DefinitionInspection { return *out }), Now: func() time.Time { return time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC) }})
}

func TestDefinitionsSourceProjectionAndNoHostFallback(t *testing.T) {
	out := authoredDefinitionRead(authoredDefinitionScope(2, 3), authoredDefinitionEntry("private-x0-file.plist", launchdLabel()+`<key>EnvironmentVariables</key><dict><key>secret</key><string>private-sensitive-value</string></dict><key>StartInterval</key><integer>60</integer>`))
	source := authoredDefinitionsSource(&out)
	if spec := source.Spec(); spec.ID != "launchd-definitions" || spec.Interval != 30*time.Second || spec.Timeout != 4*time.Second {
		t.Fatal("source schedule differs")
	}
	result := source.Collect(context.Background())
	if result.Availability != model.OK || !result.Complete || len(result.LaunchdDefinitions) != 1 || result.LaunchdDefinitions[0].Label == nil || *result.LaunchdDefinitions[0].StartInterval != 60 {
		t.Fatal("verified declarations not published")
	}
	row := result.LaunchdDefinitions[0]
	if len(row.ID) != 64 || row.SourceID != "launchd-definitions" || row.DefinitionPresent == nil || !*row.DefinitionPresent || row.Issues == nil || row.ObservedAt.IsZero() {
		t.Fatal("record contract invalid")
	}
	encoded, _ := json.Marshal(result)
	if strings.Contains(string(encoded), "private-authored-home") || strings.Contains(string(encoded), "secret") {
		t.Fatal("private scope or omitted content escaped")
	}
	*out.Entries[0].Present = false
	if !*row.DefinitionPresent {
		t.Fatal("record aliases raw inspector presence")
	}
	for _, config := range []LaunchdDefinitionsConfig{{}, {Identity: model.NewIdentity("synthetic", [32]byte{})}} {
		stub := LaunchdDefinitionsSource(config)
		if stub.Spec().Disabled != model.Unavailable || len(stub.Collect(context.Background()).LaunchdDefinitions) != 0 {
			t.Fatal("missing dependencies scanned or supplied data")
		}
	}
}

func TestDefinitionsSourceBinaryFailedAndAmbiguousRecords(t *testing.T) {
	out := authoredDefinitionRead(authoredDefinitionScope(2, 3),
		authoredDefinitionEntry("one.plist", launchdLabel()), authoredDefinitionEntry("two.plist", launchdLabel()),
		platform.RawDefinitionEntry{RelativeName: "binary.plist", Present: model.Pointer(true), Data: []byte("bplist00authored")},
		platform.RawDefinitionEntry{RelativeName: "denied.plist", Issues: []string{"definition-file-unavailable", "definition-file-unavailable"}},
	)
	result := authoredDefinitionsSource(&out).Collect(context.Background())
	if result.Availability != model.Partial || result.Complete || len(result.LaunchdDefinitions) != 4 {
		t.Fatal("partial candidates or duplicates lost")
	}
	if result.LaunchdDefinitions[0].ID == result.LaunchdDefinitions[1].ID || !launchdHasIssue(result.LaunchdDefinitions[0].Issues, "definition-label-ambiguous") || !launchdHasIssue(result.LaunchdDefinitions[1].Issues, "definition-label-ambiguous") {
		t.Fatal("equal labels merged distinct files")
	}
	if result.LaunchdDefinitions[2].DefinitionPresent == nil || result.LaunchdDefinitions[2].Label != nil || !launchdHasIssue(result.LaunchdDefinitions[2].Issues, "definition-binary-unsupported") {
		t.Fatal("binary presence or unknown fields changed")
	}
	if result.LaunchdDefinitions[3].DefinitionPresent != nil || len(result.LaunchdDefinitions[3].Issues) != 1 {
		t.Fatal("unreadable candidate gained current presence or repeated issues")
	}
}

func TestDefinitionsSourceScopeAndRetention(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	out := authoredDefinitionRead(authoredDefinitionScope(2, 3), authoredDefinitionEntry("one.plist", launchdLabel()))
	source := authoredDefinitionsSource(&out)
	store := collect.NewStore(model.Host{ID: "synthetic"}, "live", "instance", []collect.SourceSpec{source.Spec()}, at, nil)
	apply := func() collect.Result {
		result := source.Collect(context.Background())
		store.Apply("launchd-definitions", result, at, 0)
		return result
	}
	apply()
	original := store.Snapshot().LaunchdDefinitions[0].ID
	generation := store.Snapshot().Sources[0].ObservationGeneration
	for _, scope := range []*platform.DefinitionScope{nil, {UID: 501, Home: "/private-authored-home", HomeDevice: 1, HomeInode: 2}} {
		out = platform.DefinitionInspection{Availability: model.Unavailable, Scope: scope, Issues: []string{"definition-directory-unavailable"}}
		result := apply()
		snapshot := store.Snapshot()
		if result.DiscardPrevious || len(snapshot.LaunchdDefinitions) != 1 || snapshot.LaunchdDefinitions[0].ID != original || snapshot.Sources[0].Freshness != model.Stale {
			t.Fatal("unknown same scope erased dated evidence")
		}
	}
	out = platform.DefinitionInspection{Availability: model.Unavailable, Scope: authoredDefinitionScope(2, 4), Issues: []string{"definition-directory-unavailable"}}
	if result := apply(); !result.DiscardPrevious || len(store.Snapshot().LaunchdDefinitions) != 0 || store.Snapshot().Sources[0].ObservationGeneration != generation {
		t.Fatal("known changed directory retained obsolete namespace or reset generation")
	}
	out = platform.DefinitionInspection{Availability: model.Unavailable, Issues: []string{"definition-home-unavailable"}}
	apply()
	if len(store.Snapshot().LaunchdDefinitions) != 0 {
		t.Fatal("failure resurrected cleared records")
	}
	out = authoredDefinitionRead(authoredDefinitionScope(2, 4), authoredDefinitionEntry("one.plist", launchdLabel()))
	apply()
	if recovered := store.Snapshot(); recovered.LaunchdDefinitions[0].ID == original || recovered.Sources[0].ObservationGeneration <= generation {
		t.Fatal("recovery reused namespace or failed to advance")
	}
	out = platform.DefinitionInspection{Availability: model.OutOfScope}
	apply()
	if len(store.Snapshot().LaunchdDefinitions) != 0 || store.Snapshot().Sources[0].ObservationTime != nil {
		t.Fatal("out of scope retained records")
	}
}

func TestDefinitionsSourceKnownAbsenceAndLabelIdentity(t *testing.T) {
	out := authoredDefinitionRead(authoredDefinitionScope(2, 3), authoredDefinitionEntry("one.plist", launchdLabel()))
	source := authoredDefinitionsSource(&out)
	first := source.Collect(context.Background()).LaunchdDefinitions[0].ID
	out.Entries[0] = authoredDefinitionEntry("one.plist", `<key>Label</key><string>changed.label</string>`)
	if source.Collect(context.Background()).LaunchdDefinitions[0].ID != first {
		t.Fatal("label became identity")
	}
	out = authoredDefinitionRead(&platform.DefinitionScope{UID: 501, Home: "/private-authored-home", HomeDevice: 1, HomeInode: 2})
	result := source.Collect(context.Background())
	if result.Availability != model.OK || !result.Complete || !result.DiscardPrevious || len(result.LaunchdDefinitions) != 0 {
		t.Fatal("verified absence did not establish empty scope")
	}
	if again := source.Collect(context.Background()); again.DiscardPrevious {
		t.Fatal("unchanged absent scope invalidated repeatedly")
	}
}

func TestDefinitionsSourceCancellationPreservesKnownInvalidation(t *testing.T) {
	for _, mode := range []string{"cancellation", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			out := authoredDefinitionRead(authoredDefinitionScope(2, 3), authoredDefinitionEntry("one.plist", launchdLabel()))
			source := authoredDefinitionsSource(&out).(*launchdDefinitionsSource)
			at := source.config.Now()
			store := collect.NewStore(model.Host{ID: "synthetic"}, "live", "instance", []collect.SourceSpec{source.Spec()}, at, nil)
			store.Apply("launchd-definitions", source.Collect(context.Background()), at, 0)
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()
			source.config.Inspector = authoredDefinitionInspection(func(operation context.Context) platform.DefinitionInspection {
				if mode == "cancellation" {
					cancel()
				} else {
					<-operation.Done()
				}
				return authoredDefinitionRead(authoredDefinitionScope(2, 4), authoredDefinitionEntry("late.plist", launchdLabel()))
			})
			result := source.Collect(ctx)
			store.Apply("launchd-definitions", result, at, 0)
			if result.Availability != model.Unavailable || !result.DiscardPrevious || len(result.LaunchdDefinitions) != 0 || len(store.Snapshot().LaunchdDefinitions) != 0 {
				t.Fatal("canceled scope change lost invalidation or accepted late records")
			}
			source.config.Inspector = authoredDefinitionInspection(func(context.Context) platform.DefinitionInspection {
				return platform.DefinitionInspection{Availability: model.Unavailable, Scope: authoredDefinitionScope(2, 4)}
			})
			result = source.Collect(context.Background())
			store.Apply("launchd-definitions", result, at, 0)
			if result.DiscardPrevious || len(store.Snapshot().LaunchdDefinitions) != 0 {
				t.Fatal("subsequent failure restored obsolete scope")
			}
		})
	}
}

func TestDefinitionsSourceRejectsMalformedInjectedFacts(t *testing.T) {
	for name, change := range map[string]func(*platform.DefinitionInspection){
		"scope missing":        func(out *platform.DefinitionInspection) { out.Scope = nil },
		"unverified home":      func(out *platform.DefinitionInspection) { out.Scope.HomeInode = 0 },
		"unverified directory": func(out *platform.DefinitionInspection) { out.Scope.DirectoryDevice = 0; out.Scope.DirectoryInode = 0 },
		"false presence":       func(out *platform.DefinitionInspection) { out.Entries[0].Present = model.Pointer(false) },
		"private issue":        func(out *platform.DefinitionInspection) { out.Entries[0].Issues = []string{"private-error-value"} },
		"private diagnostic":   func(out *platform.DefinitionInspection) { out.Issues = []string{"private-error-value"} },
		"duplicate filename":   func(out *platform.DefinitionInspection) { out.Entries = append(out.Entries, out.Entries[0]) },
		"invalid filename":     func(out *platform.DefinitionInspection) { out.Entries[0].RelativeName = "../private.plist" },
		"nul filename":         func(out *platform.DefinitionInspection) { out.Entries[0].RelativeName = "private-\x00.plist" },

		"too many records": func(out *platform.DefinitionInspection) {
			out.Entries = make([]platform.RawDefinitionEntry, platform.DefinitionMaxFiles+1)
		},
		"too many bytes": func(out *platform.DefinitionInspection) {
			out.Entries[0].Data = make([]byte, platform.DefinitionMaxFileBytes+1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			out := authoredDefinitionRead(authoredDefinitionScope(2, 3), authoredDefinitionEntry("one.plist", launchdLabel()))
			change(&out)
			result := authoredDefinitionsSource(&out).Collect(context.Background())
			if result.Availability != model.Unavailable || result.Complete || len(result.LaunchdDefinitions) != 0 {
				t.Fatal("malformed inspection accepted")
			}
			encoded, _ := json.Marshal(result)
			if strings.Contains(string(encoded), "private-authored-home") {
				t.Fatal("rejected facts leaked")
			}
		})
	}
	first := LaunchdDefinitionIssueCodes()
	first[0] = "mutation"
	if LaunchdDefinitionIssueCodes()[0] == "mutation" {
		t.Fatal("issue vocabulary aliases callers")
	}
}

func TestDefinitionsClassificationFilenameAndEmptyScope(t *testing.T) {
	out := authoredDefinitionRead(authoredDefinitionScope(2, 3), authoredDefinitionEntry("empty.plist", ""), authoredDefinitionEntry("missing-label.plist", "<key>RunAtLoad</key><true/>"), platform.RawDefinitionEntry{RelativeName: "binary.plist", Present: model.Pointer(true), Data: []byte("bplist00synthetic")}, platform.RawDefinitionEntry{RelativeName: "denied.plist", Issues: []string{"definition-file-unavailable"}})
	source := authoredDefinitionsSource(&out)
	result := source.Collect(context.Background())
	if result.Availability != model.Partial || result.ObservationScopeID == nil {
		t.Fatal("classified scope missing")
	}
	rows := result.LaunchdDefinitions
	if rows[0].ParseStatus != "empty-dictionary" || rows[0].Label != nil || len(rows[0].Issues) != 0 || !*rows[0].DefinitionPresent || *rows[0].FileName != "empty.plist" || rows[1].ParseStatus != "parsed" || !launchdHasIssue(rows[1].Issues, "definition-label-invalid") || rows[2].ParseStatus != "unparsed" || rows[3].ParseStatus != "unparsed" || *rows[3].FileName != "denied.plist" {
		t.Fatal("candidate classification or readable filename incorrect")
	}
	out.Entries = out.Entries[:1]
	if result = source.Collect(context.Background()); result.Availability != model.OK || !result.Complete {
		t.Fatal("empty dictionary made source partial")
	}
	out.Entries[0].RelativeName = "bad\\name.plist"
	result = source.Collect(context.Background())
	if result.Availability != model.Partial || result.LaunchdDefinitions[0].FileName != nil || result.LaunchdDefinitions[0].ParseStatus != "empty-dictionary" || len(result.LaunchdDefinitions[0].Issues) != 1 || result.LaunchdDefinitions[0].Issues[0] != "definition-filename-invalid" {
		t.Fatal("unsafe filename exception lost")
	}
	out.Entries = nil
	result = source.Collect(context.Background())
	if result.Availability != model.OK || !result.Complete || result.ObservationScopeID == nil || len(result.LaunchdDefinitions) != 0 {
		t.Fatal("accepted empty inventory has no definitions scope")
	}
}

func TestDefinitionsInvalidUTF8FilenameUsesDistinctBoundedIdentity(t *testing.T) {
	first := string([]byte{0xff}) + ".plist"
	second := string([]byte{0xfe}) + ".plist"
	replacement := "\ufffd.plist"
	ordinary := "invalid-filename-bytes.ff2e706c697374.plist"
	out := authoredDefinitionRead(authoredDefinitionScope(2, 3), authoredDefinitionEntry(first, ""), authoredDefinitionEntry(second, ""), authoredDefinitionEntry(replacement, ""), authoredDefinitionEntry(ordinary, ""))
	result := authoredDefinitionsSource(&out).Collect(context.Background())
	if result.Availability != model.Partial || len(result.LaunchdDefinitions) != 4 {
		t.Fatal("invalid UTF-8 basenames erased verified candidates")
	}
	seen := map[string]bool{}
	for i, row := range result.LaunchdDefinitions {
		if seen[row.ID] {
			t.Fatal("byte names collided with each other or an ordinary name")
		}
		seen[row.ID] = true
		if row.ParseStatus != "empty-dictionary" {
			t.Fatal("basename changed parse classification")
		}
		if i < 2 {
			if row.FileName != nil || len(row.Issues) != 1 || row.Issues[0] != "definition-filename-invalid" {
				t.Fatal("invalid basename was published or issue missing")
			}
		} else if row.FileName == nil || len(row.Issues) != 0 {
			t.Fatal("ordinary UTF-8 basename altered")
		}
	}
	identity := model.NewIdentity("synthetic-host", [32]byte{1})
	scope := out.Scope
	home := identity.ID("launchd-home", definitionScopeHome(scope)...)
	directory := identity.ID("launchd-directory", home, "1", "3")
	for i, name := range []string{replacement, ordinary} {
		if result.LaunchdDefinitions[i+2].ID != identity.ID("launchd-definition", "launchd-definitions", home, directory, name) {
			t.Fatal("existing ordinary filename identity changed")
		}
	}
	out.Entries = []platform.RawDefinitionEntry{authoredDefinitionEntry(strings.Repeat(string([]byte{0xff}), 256)+".plist", "")}
	if result = authoredDefinitionsSource(&out).Collect(context.Background()); result.Availability != model.Unavailable || len(result.LaunchdDefinitions) != 0 {
		t.Fatal("oversize byte identity reached encoding or publication")
	}
}
