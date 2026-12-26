package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/adapters/adapterstest"
	"github.com/jochenrieger/aid/internal/artifacts"
	"github.com/jochenrieger/aid/internal/buildinfo"
	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/platform/platformtest"
	"github.com/jochenrieger/aid/internal/setupstore"
)

// OpenAPI is JSON syntax, which is a valid YAML 1.2 document. This bounded
// standard-library validator covers every schema keyword used by the contract.
func TestOpenAPIRepresentativeResponses(t *testing.T) {
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil || doc["openapi"] != "3.1.0" {
		t.Fatal("invalid OpenAPI")
	}
	if version := doc["info"].(map[string]any)["version"]; version != model.CollectorVersion {
		t.Fatalf("OpenAPI version %v does not match the application version %s", version, model.CollectorVersion)
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	paths := doc["paths"].(map[string]any)
	for _, preset := range collect.FixtureNames {
		app, err := NewApplication(ApplicationConfig{StateDirectory: privateTemp(t), Fixture: preset, Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}})
		if err != nil {
			t.Fatal(err)
		}
		snapshot := app.Store.Snapshot()
		// The history response is the application's own, with what the reducer
		// made of the preset's publications behind the restart markers.
		app.History.Flush()
		history := applicationHistory(t, app, "")
		// The names response is the application's own as well, read after every
		// current target the preset offers was given a name.
		_, offered := applicationNames(t, app, "GET", namesPath, nil)
		for _, target := range offered.Targets {
			if !target.Nameable || !target.Current {
				continue
			}
			members := saveMembers(target.Kind, target.RecordID, *target.Binding, "Synthetic name", 0)
			if target.Kind == "process" {
				members = processMembers(target.RecordID, *target.Binding, "Synthetic name", "Synthetic note", 0)
			}
			if code, refused := applicationNames(t, app, "POST", namesSavePath, members); code != http.StatusOK {
				t.Fatal("a fixture target refused a name", preset, code, refused.Error)
			}
		}
		saved := applicationNamesEnvelope(t, app)
		artifactView := app.Artifacts.View()
		app.Close()
		var envelope struct {
			HostID    string            `json:"hostId"`
			Mode      string            `json:"mode"`
			Available bool              `json:"available"`
			Reason    *string           `json:"reason"`
			Entries   []json.RawMessage `json:"entries"`
		}
		if json.Unmarshal(history, &envelope) != nil || envelope.HostID != snapshot.Host.ID || envelope.Mode != "fixture" || !envelope.Available || envelope.Reason != nil ||
			len(envelope.Entries) < len(collect.HistorySourceIDs()) {
			t.Fatal("fixture history envelope invalid", preset)
		}
		responses := map[string]any{
			"Snapshot":        snapshot,
			"SourcesResponse": model.SourcesResponse{SchemaVersion: snapshot.SchemaVersion, CollectorInstance: snapshot.CollectorInstance, Generation: snapshot.Generation, GeneratedAt: snapshot.GeneratedAt, Mode: snapshot.Mode, Sources: snapshot.Sources},
			"HistoryResponse": json.RawMessage(history),
			"Health":          healthResponse{Status: "ok", Info: buildinfo.Read()},
			"Error":           map[string]string{"error": "unauthorized"},
		}
		responses["NamesResponse"] = json.RawMessage(saved)
		responses["ArtifactsResponse"] = artifactView
		responses["ArtifactsConfigResponse"] = app.Artifacts.ReadConfig(t.Context())
		responses["ServicesSettingsResponse"] = servicesSettingsEnvelope(app.ServicesSettings.View())
		for name, value := range responses {
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			var decoded any
			json.Unmarshal(encoded, &decoded)
			if err = validateSchema(schemas[name].(map[string]any), decoded, schemas, name); err != nil {
				t.Fatalf("%s: %v", preset, err)
			}
		}
	}
	// An unavailable history validates as well: the application's own with
	// history off, and every other reason through a synthetic provider.
	off, err := NewApplication(ApplicationConfig{StateDirectory: privateTemp(t), Fixture: "healthy", History: "off", Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}})
	if err != nil {
		t.Fatal(err)
	}
	unavailable := map[string][]byte{"disabled": applicationHistory(t, off, "?after=1")}
	off.Close()
	for _, reason := range historyUnavailableReasons {
		handler := newHistoryHandler(t, &historyPages{page: collect.HistoryPage{HostID: "synthetic-host", Mode: "live", Reason: model.Pointer(reason)}})
		unavailable["synthetic "+string(reason)] = historyRequest(handler, "").Body.Bytes()
	}
	for name, body := range unavailable {
		var decoded any
		if err := json.Unmarshal(body, &decoded); err != nil || decoded.(map[string]any)["available"] != false || decoded.(map[string]any)["reason"] == nil {
			t.Fatal("unavailable history envelope invalid", name, err)
		}
		if err := validateSchema(schemas["HistoryResponse"].(map[string]any), decoded, schemas, "HistoryResponse"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for name, wanted := range map[string][]any{
		"Availability": {"initializing", "ok", "partial", "unavailable", "unsupported", "out-of-scope"},
		"Freshness":    {"unknown", "fresh", "stale"},
	} {
		if !reflect.DeepEqual(schemas[name].(map[string]any)["enum"], wanted) {
			t.Fatal("enum drift", name)
		}
	}
	// The history enums are the collector's closed sets, in its order.
	for _, enum := range []struct {
		name   string
		wanted []any
	}{
		{"HistoryKind", enumValues(collect.HistoryKinds())},
		{"HistoryDomain", enumValues(collect.HistoryDomains())},
		{"HistorySource", enumValues(collect.HistorySourceIDs())},
		{"HistoryReducerReason", enumValues(collect.HistoryReducerReasons())},
		{"HistoryMarkerReason", enumValues(collect.HistoryMarkerReasons())},
		{"HistoryReason", enumValues(collect.HistoryReasons())},
		{"HistoryUnavailableReason", enumValues(historyUnavailableReasons)},
		// The names enums are the closed sets of the names package and of the
		// names routes, in their order.
		{"NameKind", enumValues(names.Kinds)},
		{"NamesReason", enumValues(names.Reasons)},
		{"NameResolution", enumValues(names.Resolutions)},
		{"NameEvidence", enumValues(names.Evidences)},
		{"NameTargetReason", enumValues(names.TargetReasons)},
		{"NamesErrorCode", enumValues(namesErrorCodes)},
	} {
		if !reflect.DeepEqual(schemas[enum.name].(map[string]any)["enum"], enum.wanted) {
			t.Fatal("enum drift", enum.name)
		}
	}
	for route, name := range map[string]string{"/healthz": "Health", "/api/v1/snapshot": "Snapshot", "/api/v1/sources": "SourcesResponse", "/api/v1/history": "HistoryResponse", namesPath: "NamesResponse", artifactsPath: "ArtifactsResponse", artifactsScanStatusPath: "ArtifactsScan"} {
		get := paths[route].(map[string]any)["get"].(map[string]any)
		response := get["responses"].(map[string]any)["200"].(map[string]any)
		ref := response["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"]
		if ref != "#/components/schemas/"+name || paths[route].(map[string]any)["post"] != nil {
			t.Fatal("route schema drift", route)
		}
	}
	// Names edits and the explicit scan have no GET. An accepted names edit
	// answers with the edit envelope, which adds the subject; the read keeps
	// NamesResponse (above).
	for route, name := range map[string]string{namesSavePath: "NamesSaveRequest", namesRemovePath: "NamesRemoveRequest", namesReassociatePath: "NamesReassociateRequest"} {
		methods := paths[route].(map[string]any)
		post := methods["post"].(map[string]any)
		sent := post["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"]
		answered := post["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"]
		if len(methods) != 1 || sent != "#/components/schemas/"+name || answered != "#/components/schemas/NamesEditResponse" {
			t.Fatal("names edit route drift", route)
		}
	}
	post := paths[artifactsScanPath].(map[string]any)["post"].(map[string]any)
	if len(paths[artifactsScanPath].(map[string]any)) != 1 || post["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"] != "#/components/schemas/ArtifactsScanRequest" {
		t.Fatal("artifact scan request drift")
	}
	for _, code := range []string{"202", "409"} {
		if post["responses"].(map[string]any)[code].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"] != "#/components/schemas/ArtifactsResponse" {
			t.Fatal("artifact scan response drift")
		}
	}
	if _, has422 := post["responses"].(map[string]any)["422"]; !has422 {
		t.Fatal("artifact scan missing 422 response")
	}
	decideMethods := paths[artifactsDecidePath].(map[string]any)
	decidePost := decideMethods["post"].(map[string]any)
	if len(decideMethods) != 1 || decidePost["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"] != "#/components/schemas/ArtifactsDecideRequest" {
		t.Fatal("artifact decide request drift")
	}
	if decidePost["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"] != "#/components/schemas/ArtifactsResponse" {
		t.Fatal("artifact decide 200 response drift")
	}
	for _, code := range []string{"400", "401", "403", "404", "405", "409", "413", "415", "422", "500", "503"} {
		if _, ok := decidePost["responses"].(map[string]any)[code]; !ok {
			t.Fatalf("artifact decide missing %s response", code)
		}
	}
	if desc, _ := decidePost["responses"].(map[string]any)["503"].(map[string]any)["description"].(string); !strings.Contains(desc, "decisions-partially-published") {
		t.Fatalf("artifact decide 503 missing decisions-partially-published: %s", desc)
	}
	purgeMethods := paths[artifactsPurgePath].(map[string]any)
	purgePost := purgeMethods["post"].(map[string]any)
	if len(purgeMethods) != 1 || purgePost["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"] != "#/components/schemas/ArtifactsPurgeRequest" {
		t.Fatal("artifact purge request drift")
	}
	if purgePost["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"] != "#/components/schemas/ArtifactsPurgeResponse" {
		t.Fatal("artifact purge 200 response drift")
	}
	for _, code := range []string{"400", "401", "403", "405", "409", "413", "415", "500", "503"} {
		if _, ok := purgePost["responses"].(map[string]any)[code]; !ok {
			t.Fatalf("artifact purge missing %s response", code)
		}
	}
	if desc, _ := purgePost["responses"].(map[string]any)["503"].(map[string]any)["description"].(string); !strings.Contains(desc, "decisions-partially-published") {
		t.Fatalf("artifact purge 503 missing decisions-partially-published: %s", desc)
	}
	// Validate representative ArtifactsScanRequest and ArtifactsDecideRequest payloads.
	for _, req := range []map[string]any{
		{},
		{"project": "/synthetic/dev/repo"},
	} {
		if err := validateSchema(schemas["ArtifactsScanRequest"].(map[string]any), req, schemas, "ArtifactsScanRequest"); err != nil {
			t.Fatalf("valid ArtifactsScanRequest failed: %v", err)
		}
	}
	h, _ := newHandler(t)
	h.config.Artifacts = &syntheticArtifacts{envelope: artifacts.New(artifacts.Config{Fixture: "healthy"}).View()}
	const decideOrigin = "http://127.0.0.1:8123"
	for _, tc := range []struct {
		name  string
		body  map[string]any
		valid bool
	}{
		{"valid ephemeral", map[string]any{"decisions": []any{map[string]any{"id": "aa-0123456789abcdef", "digest": "abc", "choice": "ephemeral"}}}, true},
		{"valid keep", map[string]any{"decisions": []any{map[string]any{"id": "aa-0123456789abcdef", "digest": "abc", "choice": "keep", "reason": "Keep"}}}, true},
		{"valid preserve", map[string]any{"decisions": []any{map[string]any{"id": "aa-0123456789abcdef", "digest": "abc", "choice": "preserve"}}}, true},
		{"valid task with ttl and defer with revisit", map[string]any{"schema": "aid.artifacts-decide/v1", "decisions": []any{
			map[string]any{"id": "aa-0123456789abcdef", "digest": "abc", "choice": "task", "ttlDays": float64(7), "reason": "PR screenshots"},
			map[string]any{"id": "aa-fedcba9876543210", "digest": "def", "choice": "defer", "revisitDays": float64(14)},
		}}, true},
		{"empty decisions", map[string]any{"decisions": []any{}}, false},
		{"legacy cleanup-candidate", map[string]any{"decisions": []any{map[string]any{"id": "aa-1", "digest": "abc", "choice": "cleanup-candidate"}}}, false},
		{"task ttl zero", map[string]any{"decisions": []any{map[string]any{"id": "aa-1", "digest": "abc", "choice": "task", "ttlDays": float64(0)}}}, false},
		{"extra field", map[string]any{"decisions": []any{map[string]any{"id": "aa-1", "digest": "abc", "choice": "ephemeral", "extra": true}}}, false},
		{"keep with ttlDays", map[string]any{"decisions": []any{map[string]any{"id": "aa-1", "digest": "abc", "choice": "keep", "ttlDays": float64(7)}}}, false},
		{"keep with revisitDays", map[string]any{"decisions": []any{map[string]any{"id": "aa-1", "digest": "abc", "choice": "keep", "revisitDays": float64(7)}}}, false},
		{"ephemeral with ttlDays", map[string]any{"decisions": []any{map[string]any{"id": "aa-1", "digest": "abc", "choice": "ephemeral", "ttlDays": float64(7)}}}, false},
		{"ephemeral with revisitDays", map[string]any{"decisions": []any{map[string]any{"id": "aa-1", "digest": "abc", "choice": "ephemeral", "revisitDays": float64(7)}}}, false},
		{"preserve with ttlDays", map[string]any{"decisions": []any{map[string]any{"id": "aa-1", "digest": "abc", "choice": "preserve", "ttlDays": float64(7)}}}, false},
		{"preserve with revisitDays", map[string]any{"decisions": []any{map[string]any{"id": "aa-1", "digest": "abc", "choice": "preserve", "revisitDays": float64(7)}}}, false},
		{"task with revisitDays", map[string]any{"decisions": []any{map[string]any{"id": "aa-1", "digest": "abc", "choice": "task", "revisitDays": float64(7)}}}, false},
		{"defer with ttlDays", map[string]any{"decisions": []any{map[string]any{"id": "aa-1", "digest": "abc", "choice": "defer", "ttlDays": float64(7)}}}, false},
	} {
		t.Run("decide_"+tc.name, func(t *testing.T) {
			schemaOK := validateSchema(schemas["ArtifactsDecideRequest"].(map[string]any), tc.body, schemas, "ArtifactsDecideRequest") == nil
			if schemaOK != tc.valid {
				t.Fatalf("schema validation for %s: got %t want %t", tc.name, schemaOK, tc.valid)
			}
			rawBody, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatal(err)
			}
			w := artifactRequest(h, "POST", artifactsDecidePath, string(rawBody), decideOrigin, syntheticToken, "application/json")
			handlerOK := w.Code != http.StatusBadRequest
			if handlerOK != tc.valid {
				t.Fatalf("handler parity for %s: got code=%d body=%s want valid=%t", tc.name, w.Code, w.Body.String(), tc.valid)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		body  map[string]any
		valid bool
	}{
		{"valid purge", map[string]any{"schema": "aid.artifacts-purge/v1", "targets": []any{map[string]any{"id": "aa-0123456789abcdef", "digest": "abc"}}, "confirm": true}, true},
		{"valid purge override", map[string]any{"targets": []any{map[string]any{"id": "aa-0123456789abcdef", "digest": "abc"}}, "confirm": true, "overrideCooldown": true, "cooldownChallenge": "challenge-tok-1"}, true},
		{"cold override without challenge", map[string]any{"targets": []any{map[string]any{"id": "aa-0123456789abcdef", "digest": "abc"}}, "confirm": true, "overrideCooldown": true}, false},
		{"challenge without override", map[string]any{"targets": []any{map[string]any{"id": "aa-0123456789abcdef", "digest": "abc"}}, "confirm": true, "cooldownChallenge": "challenge-tok-1"}, false},
		{"missing confirm", map[string]any{"targets": []any{map[string]any{"id": "aa-1", "digest": "abc"}}}, false},
		{"confirm false", map[string]any{"targets": []any{map[string]any{"id": "aa-1", "digest": "abc"}}, "confirm": false}, false},
		{"empty targets", map[string]any{"targets": []any{}, "confirm": true}, false},
		{"extra field", map[string]any{"targets": []any{map[string]any{"id": "aa-1", "digest": "abc"}}, "confirm": true, "extra": 1}, false},
	} {
		t.Run("purge_"+tc.name, func(t *testing.T) {
			schemaOK := validateSchema(schemas["ArtifactsPurgeRequest"].(map[string]any), tc.body, schemas, "ArtifactsPurgeRequest") == nil
			if schemaOK != tc.valid {
				t.Fatalf("purge schema validation for %s: got %t want %t", tc.name, schemaOK, tc.valid)
			}
			rawBody, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatal(err)
			}
			w := artifactRequest(h, "POST", artifactsPurgePath, string(rawBody), decideOrigin, syntheticToken, "application/json")
			handlerOK := w.Code != http.StatusBadRequest
			if handlerOK != tc.valid {
				t.Fatalf("purge handler parity for %s: got code=%d body=%s want valid=%t", tc.name, w.Code, w.Body.String(), tc.valid)
			}
		})
	}
}

func TestOpenAPIArtifactsUnavailableAndMissing(t *testing.T) {
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		t.Fatal("invalid OpenAPI")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	h, _ := newHandler(t)
	providers := []ArtifactProvider{nil, artifacts.New(artifacts.Config{StateDirectory: filepath.Join(privateTemp(t), "absent"), ConfigFile: "/synthetic/absent/config", Tool: "/synthetic/absent/tool"})}
	for _, provider := range providers {
		h.config.Artifacts = provider
		w := artifactRequest(h, "GET", artifactsPath, "", "", syntheticToken, "")
		var decoded any
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &decoded) != nil {
			t.Fatal("unavailable artifacts response invalid")
		}
		if err := validateSchema(schemas["ArtifactsResponse"].(map[string]any), decoded, schemas, "ArtifactsResponse"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenAPIBuildHealthMetadata(t *testing.T) {
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		t.Fatal("invalid OpenAPI")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	for _, metadata := range []*debug.BuildInfo{nil,
		{Settings: []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: strings.Repeat("b", 40)}, {Key: "vcs.modified", Value: "true"}}},
		{Settings: []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: strings.Repeat("c", 40)}, {Key: "vcs.modified", Value: "false"}}},
	} {
		encoded, err := json.Marshal(healthResponse{Status: "ok", Info: buildinfo.From(metadata)})
		if err != nil {
			t.Fatal(err)
		}
		var decoded any
		if json.Unmarshal(encoded, &decoded) != nil {
			t.Fatal("invalid serialized health response")
		}
		if err := validateSchema(schemas["Health"].(map[string]any), decoded, schemas, "Health"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenAPINestedCollectionsNormalizeToArrays(t *testing.T) {
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		t.Fatal("invalid OpenAPI")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	at := time.Now().UTC()
	store := collect.NewStore(model.Host{ID: "fixture-host"}, "fixture", "test", []collect.SourceSpec{{ID: "native", Interval: 5 * time.Second}, {ID: "tailscale", Interval: 30 * time.Second}, {ID: "ddev", Interval: 30 * time.Second}, {ID: "containers", Interval: 30 * time.Second}, {ID: "launchd-definitions", Interval: 30 * time.Second}, {ID: "launchd-runtime", Interval: 30 * time.Second}, {ID: "launchd-disabled", Interval: 30 * time.Second}}, at, func(model.Snapshot) []model.Correlation {
		return []model.Correlation{{ID: "fixture-correlation", Outcome: "indeterminate"}}
	})
	store.Apply("ddev", collect.Result{Availability: model.OK, Complete: true, Projects: []model.Project{{ID: "fixture-project", State: "unknown", ObservedAt: at}}}, at, 0)
	store.Apply("containers", collect.Result{Availability: model.OK, Complete: true, ObservationScopeID: model.Pointer(strings.Repeat("b", 64)), Containers: []model.Container{{ID: strings.Repeat("a", 64), SourceID: "containers", EngineID: strings.Repeat("b", 64), ContainerID: strings.Repeat("c", 64), ObservedAt: at}}}, at, 0)
	snapshot := store.Snapshot()
	if snapshot.Projects[0].URLs == nil || snapshot.Containers[0].Names == nil || snapshot.Containers[0].Ports == nil || snapshot.Correlations[0].ListenerIDs == nil || snapshot.Correlations[0].ProcessIDs == nil || snapshot.Correlations[0].ProjectIDs == nil || snapshot.Correlations[0].Evidence == nil {
		t.Fatal("nested collection is nil")
	}
	encoded, _ := json.Marshal(snapshot)
	var decoded any
	json.Unmarshal(encoded, &decoded)
	if err = validateSchema(schemas["Snapshot"].(map[string]any), decoded, schemas, "Snapshot"); err != nil {
		t.Fatal(err)
	}
}

func TestOpenAPIContainerConstraints(t *testing.T) {
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	base := map[string]any{"id": strings.Repeat("a", 64), "sourceId": "containers", "engineId": strings.Repeat("b", 64), "containerId": strings.Repeat("c", 64), "names": []any{strings.Repeat("é", 128)}, "state": nil, "reportedHealth": nil, "ports": []any{}, "observedAt": "2026-10-03T12:00:00Z"}
	check := func(value any) error {
		return validateSchema(schemas["Container"].(map[string]any), value, schemas, "Container")
	}
	if err := check(base); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(map[string]any){
		"opaque id":      func(row map[string]any) { row["id"] = strings.Repeat("A", 64) },
		"wrong source":   func(row map[string]any) { row["sourceId"] = "ddev" },
		"missing field":  func(row map[string]any) { delete(row, "state") },
		"unknown field":  func(row map[string]any) { row["image"] = "forbidden" },
		"unknown state":  func(row map[string]any) { row["state"] = "stopped" },
		"unknown health": func(row map[string]any) { row["reportedHealth"] = "ok" },
		"name bytes":     func(row map[string]any) { row["names"] = []any{strings.Repeat("é", 129)} },
		"name count":     func(row map[string]any) { row["names"] = make([]any, 17) },
		"port count":     func(row map[string]any) { row["ports"] = make([]any, 257) },
		"port range": func(row map[string]any) {
			row["ports"] = []any{map[string]any{"privatePort": float64(0), "protocol": "tcp", "publicPort": nil, "bindAddress": nil}}
		},
		"invalid bind": func(row map[string]any) {
			row["ports"] = []any{map[string]any{"privatePort": float64(80), "protocol": "tcp", "publicPort": float64(8080), "bindAddress": "localhost"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			encoded, _ := json.Marshal(base)
			var row map[string]any
			json.Unmarshal(encoded, &row)
			change(row)
			if check(row) == nil {
				t.Fatal("invalid container accepted by schema validator")
			}
		})
	}
	for _, address := range []string{"0.0.0.0", "::", "127.0.0.1", "::1"} {
		port := map[string]any{"privatePort": float64(65535), "protocol": "sctp", "publicPort": float64(1), "bindAddress": address}
		if err := validateSchema(schemas["ContainerPort"].(map[string]any), port, schemas, "ContainerPort"); err != nil {
			t.Fatal(err)
		}
	}
	containerArray := schemas["Snapshot"].(map[string]any)["properties"].(map[string]any)["containers"].(map[string]any)
	rows := make([]any, 2049)
	if validateSchema(containerArray, rows, schemas, "containers") == nil {
		t.Fatal("oversized inventory accepted")
	}
}

func TestOpenAPIObservationScopeConstraints(t *testing.T) {
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		t.Fatal("invalid OpenAPI")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	store := collect.NewStore(model.Host{}, "fixture", "synthetic", []collect.SourceSpec{{ID: "containers", Interval: 30 * time.Second}}, time.Now(), nil)
	encoded, _ := json.Marshal(store.Snapshot().Sources[0])
	var base map[string]any
	json.Unmarshal(encoded, &base)
	check := func(row map[string]any) error {
		return validateSchema(schemas["SourceState"].(map[string]any), row, schemas, "SourceState")
	}
	for _, scope := range []any{nil, strings.Repeat("a", 64)} {
		base["observationScopeId"] = scope
		if err := check(base); err != nil {
			t.Fatal("valid nullable opaque scope rejected", err)
		}
	}
	for _, scope := range []any{"", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("A", 64), strings.Repeat("g", 64), "private-engine-path", float64(1)} {
		base["observationScopeId"] = scope
		if check(base) == nil {
			t.Fatal("invalid observation namespace accepted")
		}
	}
	delete(base, "observationScopeId")
	if check(base) == nil {
		t.Fatal("missing required nullable scope accepted")
	}
}

// The snapshot and the sources response are schema 7 only, and neither has a
// catalogue: plan 021 retired the explanations file with its object, its
// statuses and its reasons.
func TestOpenAPISnapshotIsSchemaSevenWithoutACatalogue(t *testing.T) {
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		t.Fatal("invalid OpenAPI")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	for _, retired := range []string{"Catalogue", "CatalogueEntry", "CatalogueStatus", "CatalogueReason"} {
		if _, has := schemas[retired]; has {
			t.Fatal("a retired schema is still described", retired)
		}
	}
	if properties := schemas["Snapshot"].(map[string]any)["properties"].(map[string]any); len(properties) != 16 || properties["catalogue"] != nil {
		t.Fatal("the snapshot schema does not have its sixteen members without a catalogue")
	}
	check := func(name string, value any) error {
		return validateSchema(schemas[name].(map[string]any), value, schemas, name)
	}
	decoded := func(value any) map[string]any {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var row map[string]any
		if err = json.Unmarshal(encoded, &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	at := time.Date(2026, 10, 14, 9, 30, 0, 0, time.UTC)
	store := collect.NewStore(model.Host{ID: "fixture-host"}, "fixture", "test", []collect.SourceSpec{{ID: "native", Interval: 5 * time.Second}, {ID: "tailscale", Interval: 30 * time.Second}, {ID: "ddev", Interval: 30 * time.Second}, {ID: "containers", Interval: 30 * time.Second}, {ID: "launchd-definitions", Interval: 30 * time.Second}, {ID: "launchd-runtime", Interval: 30 * time.Second}, {ID: "launchd-disabled", Interval: 30 * time.Second}}, at, nil)
	store.Apply("native", collect.Result{Availability: model.Unavailable}, at, 0)
	snapshot := decoded(store.Snapshot())
	sources := decoded(model.SourcesResponse{SchemaVersion: model.SchemaVersion, CollectorInstance: "test", Generation: 1, GeneratedAt: at, Mode: "fixture", Sources: store.Snapshot().Sources})
	if _, has := snapshot["catalogue"]; has || snapshot["schemaVersion"] != "7" || sources["schemaVersion"] != "7" || check("Snapshot", snapshot) != nil || check("SourcesResponse", sources) != nil {
		t.Fatal("the schema 7 responses do not validate")
	}
	// The object schema 6 required, as a Store without a file published it.
	absent := map[string]any{"status": "absent", "reason": nil, "observedAt": nil, "entries": []any{}}
	for _, test := range []struct {
		name, schema string
		row          map[string]any
		change       func(map[string]any)
	}{
		{"snapshot with a catalogue", "Snapshot", snapshot, func(row map[string]any) { row["catalogue"] = absent }},
		{"snapshot with a null catalogue", "Snapshot", snapshot, func(row map[string]any) { row["catalogue"] = nil }},
		{"snapshot of schema 6", "Snapshot", snapshot, func(row map[string]any) { row["schemaVersion"] = "6" }},
		{"snapshot of schema 8", "Snapshot", snapshot, func(row map[string]any) { row["schemaVersion"] = "8" }},
		{"sources with a catalogue", "SourcesResponse", sources, func(row map[string]any) { row["catalogue"] = absent }},
		{"sources of schema 6", "SourcesResponse", sources, func(row map[string]any) { row["schemaVersion"] = "6" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			row := decoded(test.row)
			test.change(row)
			if check(test.schema, row) == nil {
				t.Fatal("invalid response accepted by schema validator")
			}
		})
	}
}

type schemaDefinitionInspector struct{}

func (schemaDefinitionInspector) InspectDefinitions(context.Context) platform.DefinitionInspection {
	return platform.DefinitionInspection{Availability: model.OK, Complete: true, Scope: &platform.DefinitionScope{UID: 501, Home: "/synthetic-home", HomeDevice: 1, HomeInode: 2, DirectoryDevice: 1, DirectoryInode: 3}, Entries: []platform.RawDefinitionEntry{{RelativeName: "authored.plist", Present: model.Pointer(true), Data: []byte(`<plist><dict><key>Label</key><string>synthetic.definition</string><key>StartInterval</key><integer>60</integer></dict></plist>`)}}}
}

func TestOpenAPIDefinitionConstraints(t *testing.T) {
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		t.Fatal("invalid OpenAPI")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	source := adapters.LaunchdDefinitionsSource(adapters.LaunchdDefinitionsConfig{Identity: model.NewIdentity("synthetic", [32]byte{}), Inspector: schemaDefinitionInspector{}, Now: func() time.Time { return at }})
	encoded, _ := json.Marshal(source.Collect(context.Background()).LaunchdDefinitions[0])
	var base map[string]any
	json.Unmarshal(encoded, &base)
	check := func(value any) error {
		return validateSchema(schemas["LaunchdDefinition"].(map[string]any), value, schemas, "definition")
	}
	if err := check(base); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(map[string]any){
		"missing field": func(row map[string]any) { delete(row, "disabled") }, "private field": func(row map[string]any) { row["filename"] = "forbidden" },
		"id": func(row map[string]any) { row["id"] = strings.Repeat("A", 64) }, "source": func(row map[string]any) { row["sourceId"] = "containers" }, "false present": func(row map[string]any) { row["definitionPresent"] = false },
		"empty label": func(row map[string]any) { row["label"] = "" }, "label bytes": func(row map[string]any) { row["label"] = strings.Repeat("é", 129) },
		"interval range": func(row map[string]any) { row["startInterval"] = float64(0) }, "unknown issue": func(row map[string]any) { row["issues"] = []any{"private-error"} }, "duplicate issues": func(row map[string]any) { row["issues"] = []any{"definition-malformed", "definition-malformed"} },
		"calendar bound": func(row map[string]any) { row["startCalendarInterval"] = make([]any, 65) },
		"calendar field": func(row map[string]any) {
			row["startCalendarInterval"] = []any{map[string]any{"minute": float64(60), "hour": nil, "day": nil, "weekday": nil, "month": nil}}
		},
		"keep alive key": func(row map[string]any) {
			row["keepAlive"] = map[string]any{"kind": "conditional", "value": nil, "conditions": []any{"private-path"}, "omitted": true}
		},
	} {
		t.Run(name, func(t *testing.T) {
			var row map[string]any
			json.Unmarshal(encoded, &row)
			change(row)
			if check(row) == nil {
				t.Fatal("invalid definition accepted")
			}
		})
	}
	properties := schemas["Snapshot"].(map[string]any)["properties"].(map[string]any)
	if validateSchema(properties["launchdDefinitions"].(map[string]any), make([]any, 2049), schemas, "definitions") == nil {
		t.Fatal("definition bound not enforced")
	}
	fixture, _ := collect.FixtureSources("healthy", model.Host{ID: "synthetic"}, model.NewIdentity("synthetic", [32]byte{}), at)
	specs := []collect.SourceSpec{}
	for _, source := range fixture {
		specs = append(specs, source.Spec())
	}
	store := collect.NewStore(model.Host{ID: "synthetic"}, "fixture", "instance", specs, at, nil)
	encodedSources, _ := json.Marshal(store.Snapshot().Sources)
	var sources []any
	json.Unmarshal(encodedSources, &sources)
	if err := validateSchema(schemas["SourceInventory"].(map[string]any), sources, schemas, "sources"); err != nil {
		t.Fatal(err)
	}
	sources[4] = sources[0]
	if validateSchema(schemas["SourceInventory"].(map[string]any), sources, schemas, "sources") == nil {
		t.Fatal("duplicate source ID accepted")
	}
}

var historyUnavailableReasons = []collect.HistoryUnavailableReason{collect.HistoryDisabled, collect.HistoryForeignHost, collect.HistoryNewerFormat, collect.HistoryOlderFormat,
	collect.HistoryUnsafeFile, collect.HistoryOversize, collect.HistoryUnreadable, collect.HistoryWriteFailed}

// enumValues is one of the collector's closed sets in the shape of a decoded
// schema enum.
func enumValues[T ~string](values []T) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = string(value)
	}
	return out
}

// applicationNamesEnvelope asks the application's own handler for the names.
func applicationNamesEnvelope(t *testing.T, app *Application) []byte {
	t.Helper()
	token, err := os.ReadFile(app.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", app.URL+namesPath, nil)
	r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	w := httptest.NewRecorder()
	app.server.Handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatal("names route unavailable", w.Code)
	}
	return w.Body.Bytes()
}

// applicationHistory asks the application's own handler for a history page.
func applicationHistory(t *testing.T, app *Application, query string) []byte {
	t.Helper()
	token, err := os.ReadFile(app.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", app.URL+"/api/v1/history"+query, nil)
	r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	w := httptest.NewRecorder()
	app.server.Handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatal("history route unavailable", w.Code)
	}
	return w.Body.Bytes()
}

// historySamples holds one authored entry of every kind and marker family,
// each valid under the collector's own entry rules.
func historySamples() map[string]collect.HistoryEntry {
	at := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	earlier := at.Add(-time.Minute)
	instance, boot := model.Pointer("synthetic-instance"), model.Pointer("synthetic-boot")
	marker := func(reason collect.HistoryReason) collect.HistoryEntry {
		return collect.HistoryEntry{Sequence: 1, Kind: collect.HistoryKindMarker, Domain: collect.HistoryDomainSourceCoverage, Source: "native", Reason: model.Pointer(reason), CollectorInstance: instance, RecordedAt: at}
	}
	coverage := func(kind collect.HistoryKind) collect.HistoryEntry {
		return collect.HistoryEntry{Sequence: 1, Kind: kind, Domain: collect.HistoryDomainSourceCoverage, Source: "ddev", Label: "DDEV", ObservedAt: &at, PreviousObservedAt: &earlier, RecordedAt: at}
	}
	resource := func(kind collect.HistoryKind, domain collect.HistoryDomain, source, char, label string, before, after *collect.HistoryProjection) collect.HistoryEntry {
		return collect.HistoryEntry{Sequence: 1, Kind: kind, Domain: domain, Source: source, EntityID: model.Pointer(strings.Repeat(char, 64)), Label: label,
			Before: before, After: after, ObservedAt: &at, PreviousObservedAt: &earlier, RecordedAt: at}
	}
	route := func(funnel bool) *collect.HistoryProjection {
		return &collect.HistoryProjection{Route: &collect.HistoryRouteValue{Port: 8443, Mode: "https", Funnel: &funnel}}
	}
	container := func(state string, ports int) *collect.HistoryProjection {
		value := &collect.HistoryContainerValue{State: &state, Ports: []collect.HistoryPortValue{}, PortCount: ports}
		for i := range min(ports, 8) {
			value.Ports = append(value.Ports, collect.HistoryPortValue{PrivatePort: 8000 + i, Protocol: "tcp", PublicPort: model.Pointer(18000 + i), BindAddress: model.Pointer("127.0.0.1")})
		}
		value.PortsTruncated = ports > len(value.Ports)
		return &collect.HistoryProjection{Container: value}
	}
	listener := &collect.HistoryProjection{Listener: &collect.HistoryListenerValue{Port: 4317, Family: "IPv4", Protocol: "tcp"}}
	project := &collect.HistoryProjection{Project: &collect.HistoryProjectValue{State: "paused"}}
	samples := map[string]collect.HistoryEntry{}
	samples["restart"] = marker(collect.HistoryReasonCollectorRestarted)
	samples["boot"] = marker(collect.HistoryReasonBootRecorded)
	samples["backpressure"] = marker(collect.HistoryReasonLedgerBackpressure)
	samples["churn"] = marker(collect.HistoryReasonCoverageChurn)
	samples["gap"] = coverage(collect.HistoryKindObservationGap)
	samples["baseline"] = coverage(collect.HistoryKindBaselineEstablished)
	samples["coverage"] = coverage(collect.HistoryKindCoverageChanged)
	samples["added"] = resource(collect.HistoryKindObservedAdded, collect.HistoryDomainListener, "native", "1", "worker (port 4317)", nil, listener)
	samples["removed"] = resource(collect.HistoryKindObservedRemoved, collect.HistoryDomainProject, "ddev", "2", "sample-project", project, nil)
	samples["route"] = resource(collect.HistoryKindStateChanged, collect.HistoryDomainConfiguredRoute, "tailscale", "3", "fixture.example (port 8443)", route(false), route(true))
	samples["state"] = resource(collect.HistoryKindReportedStateChanged, collect.HistoryDomainContainer, "containers", "4", "sample-api", container("running", 1), container("exited", 1))
	samples["ports"] = resource(collect.HistoryKindPortMappingsChanged, collect.HistoryDomainContainer, "containers", "4", "sample-api", container("running", 1), container("running", 9))
	set := func(name string, change func(*collect.HistoryEntry)) {
		entry := samples[name]
		change(&entry)
		samples[name] = entry
	}
	set("boot", func(entry *collect.HistoryEntry) { entry.BootID = boot })
	set("backpressure", func(entry *collect.HistoryEntry) { entry.BootID, entry.PreviousObservedAt = boot, &earlier })
	set("churn", func(entry *collect.HistoryEntry) {
		entry.BootID, entry.Count, entry.PreviousObservedAt = boot, model.Pointer(3), &earlier
	})
	set("gap", func(entry *collect.HistoryEntry) { entry.Reason = model.Pointer(collect.HistoryReasonNotFresh) })
	set("coverage", func(entry *collect.HistoryEntry) {
		entry.Before = &collect.HistoryProjection{Coverage: &collect.HistoryCoverageValue{Availability: model.Initializing, Freshness: model.Unknown, Scope: "synthetic-scope"}}
		entry.After = &collect.HistoryProjection{Coverage: &collect.HistoryCoverageValue{Availability: model.OK, Freshness: model.Fresh, Complete: true, Scope: "synthetic-scope", Version: model.Pointer("1.2.3")}}
	})
	return samples
}

func TestOpenAPIHistoryConstraints(t *testing.T) {
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		t.Fatal("invalid OpenAPI")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	check := func(name string, value any) error {
		return validateSchema(schemas[name].(map[string]any), value, schemas, name)
	}
	decoded := func(value any) map[string]any {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var row map[string]any
		if err = json.Unmarshal(encoded, &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	samples := historySamples()
	for name, sample := range samples {
		if err := sample.Validate(); err != nil {
			t.Fatal(name, err)
		}
		if err := check("HistoryEntry", decoded(sample)); err != nil {
			t.Fatal(name, err)
		}
	}
	id, stamp := strings.Repeat("a", 64), "2026-10-04T12:00:00Z"
	side := func(row map[string]any, name string) map[string]any { return row[name].(map[string]any) }
	for _, test := range []struct {
		name, sample string
		change       func(map[string]any)
	}{
		{"unknown kind", "added", func(row map[string]any) { row["kind"] = "renamed" }},
		{"unknown domain", "added", func(row map[string]any) { row["domain"] = "process" }},
		{"unknown source", "baseline", func(row map[string]any) { row["source"] = "launchd-runtime" }},
		{"unknown reason", "gap", func(row map[string]any) { row["reason"] = "identity-limit" }},
		{"missing field", "added", func(row map[string]any) { delete(row, "count") }},
		{"unknown field", "added", func(row map[string]any) { row["directory"] = "forbidden" }},
		{"sequence zero", "added", func(row map[string]any) { row["sequence"] = float64(0) }},
		{"unsafe sequence", "added", func(row map[string]any) { row["sequence"] = float64(9007199254740992) }},
		{"label bound", "added", func(row map[string]any) { row["label"] = strings.Repeat("é", 121) }},
		{"opaque entity", "added", func(row map[string]any) { row["entityId"] = strings.Repeat("A", 64) }},
		{"resource without entity", "added", func(row map[string]any) { row["entityId"] = nil }},
		{"resource of other source", "added", func(row map[string]any) { row["source"] = "ddev" }},
		{"added with before", "added", func(row map[string]any) { row["before"] = row["after"] }},
		{"added without after", "added", func(row map[string]any) { row["after"] = nil }},
		{"removed with after", "removed", func(row map[string]any) { row["after"] = row["before"] }},
		{"resource with reason", "added", func(row map[string]any) { row["reason"] = "not-fresh" }},
		{"resource with count", "added", func(row map[string]any) { row["count"] = float64(1) }},
		{"resource with instance", "added", func(row map[string]any) { row["collectorInstance"] = "synthetic-instance" }},
		{"resource with boot", "added", func(row map[string]any) { row["bootId"] = "synthetic-boot" }},
		{"projection of other kind", "added", func(row map[string]any) { row["after"] = map[string]any{"state": "running"} }},
		{"projection field", "added", func(row map[string]any) { side(row, "after")["address"] = "127.0.0.1" }},
		{"listener family", "added", func(row map[string]any) { side(row, "after")["family"] = "IPv5" }},
		{"listener port", "added", func(row map[string]any) { side(row, "after")["port"] = float64(65536) }},
		{"project state", "removed", func(row map[string]any) { side(row, "before")["state"] = "starting" }},
		{"route mode", "route", func(row map[string]any) { side(row, "after")["mode"] = "udp" }},
		{"route funnel", "route", func(row map[string]any) { side(row, "after")["funnel"] = "false" }},
		{"container state-changed", "state", func(row map[string]any) { row["kind"] = "state-changed" }},
		{"listener reported state", "added", func(row map[string]any) { row["kind"], row["before"] = "reported-state-changed", row["after"] }},
		{"container state", "state", func(row map[string]any) { side(row, "after")["state"] = "stopped" }},
		{"port preview bound", "ports", func(row map[string]any) {
			ports := side(row, "after")["ports"].([]any)
			side(row, "after")["ports"] = append(ports, ports[0])
		}},
		{"port count bound", "ports", func(row map[string]any) { side(row, "after")["portCount"] = float64(257) }},
		{"bind address", "ports", func(row map[string]any) {
			side(row, "after")["ports"].([]any)[0].(map[string]any)["bindAddress"] = "localhost"
		}},
		{"coverage with one side", "coverage", func(row map[string]any) { row["before"] = nil }},
		{"coverage with entity", "coverage", func(row map[string]any) { row["entityId"] = id }},
		{"coverage availability", "coverage", func(row map[string]any) { side(row, "after")["availability"] = "healthy" }},
		{"coverage scope bound", "coverage", func(row map[string]any) { side(row, "after")["scope"] = strings.Repeat("s", 121) }},
		{"baseline with projection", "baseline", func(row map[string]any) { row["after"] = map[string]any{"state": "running"} }},
		{"baseline with reason", "baseline", func(row map[string]any) { row["reason"] = "not-fresh" }},
		{"gap without reason", "gap", func(row map[string]any) { row["reason"] = nil }},
		{"gap with marker reason", "gap", func(row map[string]any) { row["reason"] = "collector-restarted" }},
		{"gap in a resource domain", "gap", func(row map[string]any) { row["domain"] = "project" }},
		{"marker with label", "restart", func(row map[string]any) { row["label"] = "Native listeners" }},
		{"marker with reducer reason", "restart", func(row map[string]any) { row["reason"] = "not-fresh" }},
		{"marker without reason", "restart", func(row map[string]any) { row["reason"] = nil }},
		{"marker without instance", "restart", func(row map[string]any) { row["collectorInstance"] = nil }},
		{"marker with observation", "restart", func(row map[string]any) { row["observedAt"] = stamp }},
		{"marker with entity", "restart", func(row map[string]any) { row["entityId"] = id }},
		{"marker in resource domain", "restart", func(row map[string]any) { row["domain"] = "listener" }},
		{"restart marker with boot", "restart", func(row map[string]any) { row["bootId"] = "synthetic-boot" }},
		{"restart marker with count", "restart", func(row map[string]any) { row["count"] = float64(1) }},
		{"boot marker without boot", "boot", func(row map[string]any) { row["bootId"] = nil }},
		{"boot marker with previous", "boot", func(row map[string]any) { row["previousObservedAt"] = stamp }},
		{"backpressure with count", "backpressure", func(row map[string]any) { row["count"] = float64(1) }},
		{"negative count", "churn", func(row map[string]any) { row["count"] = float64(-1) }},
		{"empty boot", "churn", func(row map[string]any) { row["bootId"] = "" }},
		{"recorded time", "added", func(row map[string]any) { row["recordedAt"] = "yesterday" }},
		{"missing recorded time", "added", func(row map[string]any) { row["recordedAt"] = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			row := decoded(samples[test.sample])
			test.change(row)
			if check("HistoryEntry", row) == nil {
				t.Fatal("invalid history entry accepted by schema validator")
			}
		})
	}

	rows := []any{decoded(samples["restart"]), decoded(samples["added"])}
	rows[1].(map[string]any)["sequence"] = float64(2)
	available := func() map[string]any {
		return map[string]any{"historySchemaVersion": "1", "hostId": "synthetic-host", "mode": "live", "available": true, "reason": nil, "ledgerId": strings.Repeat("0", 32),
			"sequence": float64(2), "retainedFrom": float64(1), "dropped": float64(0), "entryCount": float64(2), "truncated": false, "entries": rows}
	}
	unavailable := func() map[string]any {
		return map[string]any{"historySchemaVersion": "1", "hostId": "synthetic-host", "mode": "live", "available": false, "reason": "disabled", "ledgerId": nil,
			"sequence": float64(0), "retainedFrom": nil, "dropped": float64(0), "entryCount": float64(0), "truncated": false, "entries": []any{}}
	}
	for name, envelope := range map[string]map[string]any{"available": available(), "unavailable": unavailable()} {
		if err := check("HistoryResponse", envelope); err != nil {
			t.Fatal(name, err)
		}
	}
	// The envelope bounds are the collector's: its view grows to the compaction
	// trigger of 110 percent of the entry cap, and a page to the page limit.
	bounds := schemas["HistoryResponse"].(map[string]any)["properties"].(map[string]any)
	if bounds["entryCount"].(map[string]any)["maximum"] != float64(collect.HistoryEntryCap+collect.HistoryEntryCap/10) ||
		bounds["entries"].(map[string]any)["maxItems"] != float64(collect.HistoryPageLimit) {
		t.Fatal("history envelope bound drift")
	}
	for _, test := range []struct {
		name   string
		base   func() map[string]any
		change func(map[string]any)
	}{
		{"schema version", available, func(row map[string]any) { row["historySchemaVersion"] = "2" }},
		{"mode", available, func(row map[string]any) { row["mode"] = "test" }},
		{"missing field", available, func(row map[string]any) { delete(row, "truncated") }},
		{"unknown field", available, func(row map[string]any) { row["path"] = "forbidden" }},
		{"available with reason", available, func(row map[string]any) { row["reason"] = "disabled" }},
		{"available without ledger", available, func(row map[string]any) { row["ledgerId"] = nil }},
		{"ledger pattern", available, func(row map[string]any) { row["ledgerId"] = strings.Repeat("0", 31) }},
		{"retained from zero", available, func(row map[string]any) { row["retainedFrom"] = float64(0) }},
		{"negative dropped", available, func(row map[string]any) { row["dropped"] = float64(-1) }},
		{"view bound", available, func(row map[string]any) { row["entryCount"] = float64(5501) }},
		{"page bound", available, func(row map[string]any) { row["entries"] = make([]any, 1001) }},
		{"invalid entry", available, func(row map[string]any) { row["entries"] = []any{map[string]any{"sequence": float64(1)}} }},
		{"unavailable without cause", unavailable, func(row map[string]any) { row["reason"] = nil }},
		{"unknown cause", unavailable, func(row map[string]any) { row["reason"] = "busy" }},
		{"unavailable with ledger", unavailable, func(row map[string]any) { row["ledgerId"] = strings.Repeat("0", 32) }},
		{"unavailable with sequence", unavailable, func(row map[string]any) { row["sequence"] = float64(1) }},
		{"unavailable with entries", unavailable, func(row map[string]any) { row["entries"] = rows[:1] }},
		{"unavailable truncated", unavailable, func(row map[string]any) { row["truncated"] = true }},
	} {
		t.Run("envelope "+test.name, func(t *testing.T) {
			envelope := test.base()
			test.change(envelope)
			if check("HistoryResponse", envelope) == nil {
				t.Fatal("invalid history envelope accepted by schema validator")
			}
		})
	}
}

func validateSchema(schema map[string]any, value any, schemas map[string]any, at string) error {
	allowed := map[string]bool{"$ref": true, "anyOf": true, "oneOf": true, "type": true, "enum": true, "format": true, "required": true, "additionalProperties": true, "properties": true, "items": true, "description": true, "pattern": true, "maxLength": true, "x-max-utf8-bytes": true, "maxItems": true, "maxProperties": true, "minimum": true, "exclusiveMinimum": true, "maximum": true, "minLength": true, "uniqueItems": true, "minItems": true, "allOf": true, "contains": true, "minContains": true, "maxContains": true}
	for keyword := range schema {
		if !allowed[keyword] {
			return fmt.Errorf("unchecked schema keyword at %s: %s", at, keyword)
		}
	}
	if ref, ok := schema["$ref"].(string); ok {
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		resolved, ok := schemas[name].(map[string]any)
		if !ok {
			return fmt.Errorf("unresolved reference at %s", at)
		}
		return validateSchema(resolved, value, schemas, at)
	}
	if choices, ok := schema["oneOf"].([]any); ok {
		matches := 0
		for _, choice := range choices {
			if validateSchema(choice.(map[string]any), value, schemas, at) == nil {
				matches++
			}
		}
		if matches != 1 {
			return fmt.Errorf("oneOf matched %d branches at %s", matches, at)
		}
		if _, typed := schema["type"]; !typed {
			return nil
		}
	}
	if choices, ok := schema["anyOf"].([]any); ok {
		for _, choice := range choices {
			if validateSchema(choice.(map[string]any), value, schemas, at) == nil {
				return nil
			}
		}
		return fmt.Errorf("nullable type mismatch at %s", at)
	}
	if choices, ok := schema["allOf"].([]any); ok {
		for _, choice := range choices {
			if err := validateSchema(choice.(map[string]any), value, schemas, at); err != nil {
				return err
			}
		}
	}
	if rule, ok := schema["contains"].(map[string]any); ok {
		rows, ok := value.([]any)
		if !ok {
			return fmt.Errorf("contains expects array at %s", at)
		}
		matches := 0
		for _, row := range rows {
			if validateSchema(rule, row, schemas, at) == nil {
				matches++
			}
		}
		low, high := 1, len(rows)
		if n, ok := schema["minContains"].(float64); ok {
			low = int(n)
		}
		if n, ok := schema["maxContains"].(float64); ok {
			high = int(n)
		}
		if matches < low || matches > high {
			return fmt.Errorf("source identity coverage at %s", at)
		}
		if _, typed := schema["type"]; !typed {
			return nil
		}
	}
	if enums, ok := schema["enum"].([]any); ok {
		found := false
		for _, candidate := range enums {
			if reflect.DeepEqual(candidate, value) {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("enum mismatch at %s", at)
		}
	}
	switch schema["type"] {
	case "null":
		if value != nil {
			return fmt.Errorf("expected null at %s", at)
		}
	case "string":
		str, ok := value.(string)
		if !ok {
			return fmt.Errorf("expected string at %s", at)
		}
		if n, ok := schema["minLength"].(float64); ok && utf8.RuneCountInString(str) < int(n) {
			return fmt.Errorf("string minimum at %s", at)
		}
		if schema["format"] == "date-time" {
			if _, err := time.Parse(time.RFC3339Nano, str); err != nil {
				return fmt.Errorf("invalid time at %s", at)
			}
		}
		if format := schema["format"]; format == "ipv4" || format == "ipv6" {
			ip, err := netip.ParseAddr(str)
			if err != nil || ip.Zone() != "" || (format == "ipv4" && !ip.Is4()) || (format == "ipv6" && !ip.Is6()) {
				return fmt.Errorf("invalid IP literal at %s", at)
			}
		}
		if bound, exists := schema["maxLength"].(float64); exists && utf8.RuneCountInString(str) > int(bound) {
			return fmt.Errorf("string character bound at %s", at)
		}
		if bound, exists := schema["x-max-utf8-bytes"].(float64); exists && (!utf8.ValidString(str) || len(str) > int(bound)) {
			return fmt.Errorf("string UTF-8 byte bound at %s", at)
		}
		if pattern, exists := schema["pattern"].(string); exists {
			matched, err := regexp.MatchString(pattern, str)
			if err != nil || !matched {
				return fmt.Errorf("string pattern at %s", at)
			}
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("expected boolean at %s", at)
		}
	case "integer", "number":
		number, ok := value.(float64)
		if !ok || (schema["type"] == "integer" && number != float64(int64(number))) {
			return fmt.Errorf("expected integer at %s", at)
		}
		if bound, exists := schema["minimum"].(float64); exists && number < bound {
			return fmt.Errorf("integer below minimum at %s", at)
		}
		if bound, exists := schema["exclusiveMinimum"].(float64); exists && number <= bound {
			return fmt.Errorf("number not above exclusiveMinimum at %s", at)
		}
		if bound, exists := schema["maximum"].(float64); exists && number > bound {
			return fmt.Errorf("integer above maximum at %s", at)
		}
	case "array":
		rows, ok := value.([]any)
		if !ok {
			return fmt.Errorf("expected array at %s", at)
		}
		if bound, exists := schema["maxItems"].(float64); exists && len(rows) > int(bound) {
			return fmt.Errorf("array bound at %s", at)
		}
		if bound, exists := schema["minItems"].(float64); exists && len(rows) < int(bound) {
			return fmt.Errorf("array minimum at %s", at)
		}
		if schema["uniqueItems"] == true {
			for i, row := range rows {
				for _, previous := range rows[:i] {
					if reflect.DeepEqual(row, previous) {
						return fmt.Errorf("duplicate array item at %s", at)
					}
				}
			}
		}
		for _, row := range rows {
			if err := validateSchema(schema["items"].(map[string]any), row, schemas, at+"[]"); err != nil {
				return err
			}
		}
	case "object":
		object, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("expected object at %s", at)
		}
		properties, _ := schema["properties"].(map[string]any)
		if bound, ok := schema["maxProperties"].(float64); ok && len(object) > int(bound) {
			return fmt.Errorf("too many properties at %s", at)
		}
		requiredFields, _ := schema["required"].([]any)
		for _, required := range requiredFields {
			if _, ok := object[required.(string)]; !ok {
				return fmt.Errorf("missing field at %s.%s", at, required)
			}
		}
		for name, field := range object {
			property, known := properties[name].(map[string]any)
			if !known && schema["additionalProperties"] == false {
				return fmt.Errorf("unknown field at %s.%s", at, name)
			}
			if known {
				if err := validateSchema(property, field, schemas, at+"."+name); err != nil {
					return err
				}
			} else if rule, ok := schema["additionalProperties"].(map[string]any); ok {
				if err := validateSchema(rule, field, schemas, at+"."+name); err != nil {
					return err
				}
			}
		}
	default:
		return fmt.Errorf("unsupported schema type at %s", at)
	}
	return nil
}

// The inspector and all dependencies are synthetic. This verifies actual source
// output publication without executing a host scan or starting an application.
func TestOpenAPILiveShapedParserSnapshot(t *testing.T) {
	at := time.Date(2026, 10, 2, 12, 35, 0, 0, time.UTC)
	uid := int64(501)
	identity := model.NewIdentity("fixture-host", [32]byte{1})
	host := model.Host{ID: "fixture-host", OS: "darwin", Architecture: "arm64", CollectorVersion: model.CollectorVersion, BootIDReason: model.Pointer("not-yet-observed")}
	started := time.Date(2026, 10, 2, 12, 34, 56, 0, time.UTC)
	inspector := &platformtest.Inspector{Rows: []platformtest.Process{
		{Row: platform.RawProcess{PID: 201, PPID: 1, UID: 501, Start: started, Command: []byte("fixture")}, Label: "argv display", Name: "native fixture", CWD: "/fixture/project", Executable: "/fixture/tools/server", Listeners: []platform.RawListener{{Family: "IPv4", Address: "0.0.0.0", Port: 8080}}},
		{Row: platform.RawProcess{PID: 202, PPID: 1, UID: 501, Start: started, Command: []byte("second")}, Label: "second display", Name: "native second", CWD: "/fixture/other", Listeners: []platform.RawListener{{Family: "IPv6", Address: "::1", Port: 8081}}},
	}}
	source := platform.NativeSource(platform.Config{Inspector: inspector, Identity: identity, Host: host, Platform: "darwin", UID: &uid, Now: func() time.Time { return at }, BootReader: func() (string, error) { return "11111111-2222-3333-4444-555555555555", nil }})
	native := source.Collect(context.Background())
	if native.Availability != model.OK || !native.Complete || len(native.Diagnostics) != 0 || len(native.Processes) != 2 || len(native.Listeners) != 2 || native.VerifiedBootID == nil {
		t.Fatal("synthetic native result invalid", native)
	}
	// The schema is checked with a published path and with a null one that
	// carries its reason.
	if first, second := native.Processes[0], native.Processes[1]; first.ExecutablePath == nil || *first.ExecutablePath != "/fixture/tools/server" || first.ExecutablePathReason != nil || second.ExecutablePath != nil || *second.ExecutablePathReason != "process-gone-or-not-returned" {
		t.Fatal("synthetic executable paths invalid")
	}
	config := `{"TCP":{"80":{"HTTP":true}},"Web":{"fixture.ts.net:80":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8080"}}}},"AllowFunnel":{"fixture.ts.net:80":false},"Services":{"svc:fixture":{"TCP":{"443":{"HTTPS":true}},"Web":{"service.ts.net:443":{"Handlers":{"/":{"Proxy":"http://[::1]:8081"}}}}}}}`
	serve := adapters.ParseServe(collect.CommandResult{ExitCode: 0, Stdout: []byte(config)}, identity, at)
	if serve.Availability != model.OK || !serve.Complete || len(serve.Exposures) != 2 {
		t.Fatal("synthetic Serve result invalid", serve)
	}
	containers := adapters.ParseContainers([]byte(`[{"Id":"`+strings.Repeat("a", 64)+`","Names":["/fixture-container"],"State":"running","Health":{"Status":"healthy"},"Ports":[{"PrivatePort":8080,"Type":"tcp","PublicPort":18080,"IP":"127.0.0.1"},{"PrivatePort":9000,"Type":"udp"}]}]`), identity, identity.ID("container-engine", "synthetic-engine"), at)
	if containers.Availability != model.OK || !containers.Complete || len(containers.Containers) != 1 {
		t.Fatal("synthetic container result invalid")
	}
	definitions := adapters.LaunchdDefinitionsSource(adapters.LaunchdDefinitionsConfig{Identity: identity, Inspector: schemaDefinitionInspector{}, Now: func() time.Time { return at }})
	store := collect.NewStore(host, "live", "synthetic-instance", []collect.SourceSpec{source.Spec(), {ID: "tailscale", Interval: 30 * time.Second, Coverage: "configured-serve-routes"}, adapterstest.Spec(), {ID: "containers", Interval: 30 * time.Second, Coverage: adapters.ContainersCoverage}, definitions.Spec(), {ID: "launchd-runtime", Interval: 30 * time.Second}, {ID: "launchd-disabled", Interval: 30 * time.Second}}, at, collect.NewCorrelator(identity))
	store.Apply("native", native, at, time.Millisecond)
	store.Apply("tailscale", serve, at, time.Millisecond)
	// An authored observation in the shape of the live DDEV observer.
	store.Apply("ddev", adapterstest.Result(identity, at), at, time.Millisecond)
	store.Apply("containers", containers, at, time.Millisecond)
	store.Apply("launchd-definitions", definitions.Collect(context.Background()), at, time.Millisecond)
	snapshot := store.Snapshot()
	if len(snapshot.Correlations) != 2 || snapshot.Host.BootID == nil || *snapshot.Host.BootID != *native.VerifiedBootID {
		t.Fatal("parser publication invalid", snapshot.Correlations)
	}
	for _, c := range snapshot.Correlations {
		if c.Outcome != "matched" || len(c.ListenerIDs) != 1 || len(c.ProcessIDs) != 1 {
			t.Fatal(c)
		}
	}
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err = json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	for name, value := range map[string]any{"Snapshot": snapshot, "SourcesResponse": model.SourcesResponse{SchemaVersion: snapshot.SchemaVersion, CollectorInstance: snapshot.CollectorInstance, Generation: snapshot.Generation, GeneratedAt: snapshot.GeneratedAt, Mode: snapshot.Mode, Sources: snapshot.Sources}} {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var decoded any
		if err = json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		if err = validateSchema(schemas[name].(map[string]any), decoded, schemas, name); err != nil {
			t.Fatal(err)
		}
	}
	if inspector.Calls == 0 {
		t.Fatal("synthetic inspector was not used")
	}
}

func TestOpenAPILaunchdSelectedFactsAndDefinitionClassification(t *testing.T) {
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		t.Fatal("invalid OpenAPI")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	common := map[string]any{"id": strings.Repeat("a", 64), "sourceId": "launchd-runtime", "label": "literal\n\t<label>", "uid": float64(501), "scopeId": strings.Repeat("b", 64), "selectionScopeId": strings.Repeat("c", 64), "selectionGeneration": float64(7), "observedAt": "2026-10-03T12:00:00Z", "context": "caller", "listed": true, "pid": nil, "lastExit": float64(-9)}
	check := func(name string, row map[string]any) error {
		return validateSchema(schemas[name].(map[string]any), row, schemas, name)
	}
	if err := check("LaunchdRuntime", common); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(map[string]any){"false with exit": func(r map[string]any) { r["listed"] = false }, "unknown with PID": func(r map[string]any) { r["listed"] = nil; r["pid"] = float64(7); r["lastExit"] = nil }, "listed needs exit": func(r map[string]any) { r["lastExit"] = nil }, "context": func(r map[string]any) { r["context"] = "gui" }, "UID": func(r map[string]any) { r["uid"] = float64(0) }, "generation": func(r map[string]any) { r["selectionGeneration"] = float64(0) }, "unsafe generation": func(r map[string]any) { r["selectionGeneration"] = float64(9007199254740992) }, "source": func(r map[string]any) { r["sourceId"] = "launchd-disabled" }, "opaque scope": func(r map[string]any) { r["scopeId"] = strings.Repeat("A", 64) }, "PID bound": func(r map[string]any) { r["pid"] = float64(2147483648) }, "exit bound": func(r map[string]any) { r["lastExit"] = float64(-2147483649) }, "missing": func(r map[string]any) { delete(r, "listed") }, "private": func(r map[string]any) { r["rawCommand"] = "forbidden" }} {
		t.Run(name, func(t *testing.T) {
			encoded, _ := json.Marshal(common)
			var row map[string]any
			json.Unmarshal(encoded, &row)
			change(row)
			if check("LaunchdRuntime", row) == nil {
				t.Fatal("invalid runtime fact accepted")
			}
		})
	}
	for _, listed := range []any{false, nil} {
		common["listed"] = listed
		common["lastExit"] = nil
		if err := check("LaunchdRuntime", common); err != nil {
			t.Fatal("valid missing/unknown tuple rejected")
		}
	}
	delete(common, "listed")
	delete(common, "pid")
	delete(common, "lastExit")
	common["sourceId"] = "launchd-disabled"
	common["context"] = "gui"
	for _, state := range []string{"enabled", "disabled", "not-reported", "unknown"} {
		common["overrideState"] = state
		if err := check("LaunchdDisabled", common); err != nil {
			t.Fatal(err)
		}
	}
	common["overrideState"] = "effectively-enabled"
	if check("LaunchdDisabled", common) == nil {
		t.Fatal("effective enablement inferred")
	}
	definition := map[string]any{"id": strings.Repeat("d", 64), "sourceId": "launchd-definitions", "fileName": "empty.plist", "parseStatus": "empty-dictionary", "definitionPresent": true, "label": nil, "disabled": nil, "startInterval": nil, "startCalendarInterval": nil, "runAtLoad": nil, "keepAlive": nil, "issues": []any{}, "observedAt": "2026-10-03T12:00:00Z"}
	if err := check("LaunchdDefinition", definition); err != nil {
		t.Fatal(err)
	}
	for _, classification := range []string{"parsed", "empty-dictionary"} {
		candidate := make(map[string]any, len(definition))
		for key, value := range definition {
			candidate[key] = value
		}
		candidate["fileName"] = ".plist"
		candidate["parseStatus"] = classification
		if classification == "parsed" {
			candidate["label"] = "synthetic.suffix-only-file"
		}
		if err := check("LaunchdDefinition", candidate); err != nil {
			t.Fatalf("valid suffix-only basename (%s): %v", classification, err)
		}
	}
	definition["issues"] = []any{"definition-label-invalid"}
	if check("LaunchdDefinition", definition) == nil {
		t.Fatal("empty dictionary got declaration issues")
	}
	definition["issues"] = []any{"definition-filename-invalid"}
	definition["fileName"] = nil
	if err := check("LaunchdDefinition", definition); err != nil {
		t.Fatal("empty dictionary filename exception rejected")
	}
	definition["label"] = "guessed"
	if check("LaunchdDefinition", definition) == nil {
		t.Fatal("empty dictionary label inferred")
	}
	for _, name := range []string{"launchdRuntime", "launchdDisabled"} {
		property := schemas["Snapshot"].(map[string]any)["properties"].(map[string]any)[name].(map[string]any)
		if validateSchema(property, make([]any, 2049), schemas, name) == nil {
			t.Fatal("selected record bound omitted")
		}
	}
}

// Every envelope below is the handler's own answer over synthetic records.
func TestOpenAPINamesConstraints(t *testing.T) {
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		t.Fatal("invalid OpenAPI")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	check := func(name string, value any) error {
		return validateSchema(schemas[name].(map[string]any), value, schemas, name)
	}
	envelope := func(setup *namesSetup) map[string]any {
		t.Helper()
		w, _ := namesDo(setup.handler, "GET", namesOrigin+namesPath, "", nil)
		var decoded map[string]any
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &decoded) != nil {
			t.Fatal("the names route did not answer", w.Code)
		}
		return decoded
	}

	// One store with a matched job, a matched route, a job whose label
	// changed and a job that a partial observation no longer lists, beside a
	// file that cannot be named; and with a program that two processes run, a
	// program that is not listed and a process that cannot be read.
	setup := newNamesSetup(t, names.OpenMemory("synthetic-host"))
	setup.observeProcesses(namesAt, nameProcess(opaque("1"), programPath, programDir, namesAt), nameProcess(opaque("4"), secondPath, programDir, namesAt))
	job := nameDefinition(opaque("a"), "synthetic.sync.plist", "synthetic.sync", namesAt)
	setup.observeDefinitions(namesAt, model.OK, job, nameDefinition(opaque("b"), "synthetic.moved.plist", "synthetic.moved", namesAt), nameDefinition(opaque("c"), "synthetic.gone.plist", "synthetic.gone", namesAt))
	setup.observeRoutes(namesAt, nameRoute(opaque("e"), "synthetic.example", namesAt))
	if err = check("NamesResponse", envelope(setup)); err != nil {
		t.Fatal("empty store:", err)
	}
	for _, target := range setup.read(t).Targets {
		members := saveMembers(target.Kind, target.RecordID, *target.Binding, "Name <of> "+target.Kind, 0)
		if target.Kind == "process" {
			members = processMembers(target.RecordID, *target.Binding, "Name <of> "+target.Kind, "Note <of> "+target.Kind, 0)
		}
		if code, reason, _ := setup.edit(namesSavePath, members); code != http.StatusOK {
			t.Fatal("a synthetic target refused its name", code, reason)
		}
	}
	unreadable := nameProcess(opaque("3"), programPath, programDir, namesAt)
	unreadable.CWD, unreadable.CWDReason = nil, model.Pointer("cwd-denied")
	setup.observeProcesses(namesAt, nameProcess(opaque("1"), programPath, programDir, namesAt), nameProcess(opaque("2"), programPath, programDir, namesAt), unreadable)
	broken := nameDefinition(opaque("d"), "synthetic.broken.plist", "ignored", namesAt)
	broken.ParseStatus, broken.Label = "unparsed", nil
	setup.observeDefinitions(namesAt, model.Partial, job, nameDefinition(opaque("b"), "synthetic.moved.plist", "synthetic.relabelled", namesAt), broken)
	available := envelope(setup)
	if err = check("NamesResponse", available); err != nil {
		t.Fatal(err)
	}
	// row finds a saved name by kind and resolution, target a descriptor.
	row := func(body map[string]any, kind, resolution string) map[string]any {
		t.Helper()
		for _, value := range body["names"].([]any) {
			if candidate := value.(map[string]any); candidate["kind"] == kind && candidate["resolution"] == resolution {
				return candidate
			}
		}
		t.Fatal("the envelope holds no such name", kind, resolution)
		return nil
	}
	target := func(body map[string]any, recordID string) map[string]any {
		t.Helper()
		for _, value := range body["targets"].([]any) {
			if candidate := value.(map[string]any); candidate["recordId"] == recordID {
				return candidate
			}
		}
		t.Fatal("the envelope holds no such target", recordID)
		return nil
	}
	if row(available, "scheduled", "not-present")["evidence"] != "partial" || target(available, opaque("d"))["nameable"] != false || available["revision"] != float64(6) || len(available["names"].([]any)) != 6 {
		t.Fatal("the sample envelope does not hold what the cases below change")
	}
	// The version 2 envelope with its process entries: one matched to both
	// processes of its program, one unverified without a candidate.
	program, lost := row(available, "process", "matched"), row(available, "process", "unverified")
	if available["namesSchemaVersion"] != "2" || program["note"] != "Note <of> process" || program["hidden"] != false || program["record"].(map[string]any)["id"] != opaque("1") ||
		len(lost["candidateIds"].([]any)) != 0 || lost["evidence"] != "current" || target(available, opaque("1"))["nameId"] != program["nameId"] || target(available, opaque("2"))["nameId"] != program["nameId"] ||
		target(available, opaque("3"))["reason"] != "directory-unknown" || row(available, "route", "matched")["note"] != "" || row(available, "route", "matched")["hidden"] != false {
		t.Fatal("the sample envelope does not hold the process entries the cases below change")
	}
	proof := func(body map[string]any, kind string) map[string]any {
		return row(body, kind, "matched")["record"].(map[string]any)
	}
	for _, test := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"schema version", func(body map[string]any) { body["namesSchemaVersion"] = "3" }},
		{"schema version of the build before", func(body map[string]any) { body["namesSchemaVersion"] = "1" }},
		{"unknown field", func(body map[string]any) { body["path"] = "forbidden" }},
		{"missing field", func(body map[string]any) { delete(body, "targetsTruncated") }},
		{"mode", func(body map[string]any) { body["mode"] = "test" }},
		{"unsafe revision", func(body map[string]any) { body["revision"] = float64(9007199254740992) }},
		{"available names beside a reason of an unusable store", func(body map[string]any) { body["reason"] = "malformed" }},
		{"unknown reason", func(body map[string]any) { body["reason"] = "busy" }},
		{"unavailable without a reason", func(body map[string]any) { body["available"] = false }},
		{"unavailable with names", func(body map[string]any) { body["available"], body["reason"] = false, "malformed" }},
		{"too many targets", func(body map[string]any) { body["targets"] = make([]any, len(names.Kinds)*names.MaxTargetsPerKind+1) }},
		{"resolved against no generation", func(body map[string]any) { delete(body["resolvedAgainst"].(map[string]any), "generation") }},
		{"matched without proof", func(body map[string]any) { row(body, "scheduled", "matched")["record"] = nil }},
		{"matched with candidates", func(body map[string]any) { row(body, "scheduled", "matched")["candidateIds"] = []any{opaque("a")} }},
		{"matched on partial evidence", func(body map[string]any) { row(body, "scheduled", "matched")["evidence"] = "partial" }},
		{"changed with proof", func(body map[string]any) { row(body, "scheduled", "changed")["record"] = proof(body, "scheduled") }},
		{"changed without a candidate", func(body map[string]any) { row(body, "scheduled", "changed")["candidateIds"] = []any{} }},
		{"absent with a candidate", func(body map[string]any) { row(body, "scheduled", "not-present")["candidateIds"] = []any{opaque("c")} }},
		{"absent with proof", func(body map[string]any) { row(body, "scheduled", "not-present")["record"] = proof(body, "scheduled") }},
		{"a resolution that claims removal", func(body map[string]any) { row(body, "scheduled", "not-present")["resolution"] = "removed" }},
		{"evidence that claims health", func(body map[string]any) { row(body, "scheduled", "matched")["evidence"] = "running" }},
		{"proof of another kind", func(body map[string]any) { row(body, "scheduled", "matched")["record"] = proof(body, "route") }},
		{"proof without a field", func(body map[string]any) { delete(proof(body, "route"), "listenerMode") }},
		{"proof with a timestamp", func(body map[string]any) { proof(body, "scheduled")["observedAt"] = "2026-10-06T09:00:00Z" }},
		{"proof with an empty label", func(body map[string]any) { proof(body, "scheduled")["label"] = "" }},
		{"entry revision zero", func(body map[string]any) { row(body, "route", "matched")["revision"] = float64(0) }},
		{"empty name", func(body map[string]any) { row(body, "route", "matched")["name"] = "" }},
		{"name beyond its bytes", func(body map[string]any) {
			row(body, "route", "matched")["name"] = strings.Repeat("é", names.MaxNameBytes/2+1)
		}},
		{"name ID", func(body map[string]any) { row(body, "route", "matched")["nameId"] = opaque("a") }},
		{"save time", func(body map[string]any) { row(body, "route", "matched")["savedAt"] = "yesterday" }},
		{"unknown kind", func(body map[string]any) { row(body, "route", "matched")["kind"] = "container" }},
		{"a route entry called a process", func(body map[string]any) { row(body, "route", "matched")["kind"] = "process" }},
		{"a note on a route", func(body map[string]any) { row(body, "route", "matched")["note"] = "A note" }},
		{"a note on a scheduled job", func(body map[string]any) { row(body, "scheduled", "matched")["note"] = "A note" }},
		{"an entry without a note member", func(body map[string]any) { delete(row(body, "route", "matched"), "note") }},
		{"an entry without a hidden member", func(body map[string]any) { delete(row(body, "process", "matched"), "hidden") }},
		{"a hidden choice on a route entry", func(body map[string]any) { row(body, "route", "matched")["hidden"] = true }},
		{"a hidden choice on a scheduled entry", func(body map[string]any) { row(body, "scheduled", "matched")["hidden"] = true }},
		{"hidden as text", func(body map[string]any) { row(body, "process", "matched")["hidden"] = "false" }},
		{"hidden as the text true", func(body map[string]any) { row(body, "process", "matched")["hidden"] = "true" }},
		{"hidden as a number", func(body map[string]any) { row(body, "process", "matched")["hidden"] = float64(1) }},
		{"a process entry without a name, a note and a hidden choice", func(body map[string]any) {
			row(body, "process", "matched")["name"], row(body, "process", "matched")["note"] = "", ""
		}},
		{"a note beyond its bytes", func(body map[string]any) {
			row(body, "process", "matched")["note"] = strings.Repeat("é", names.MaxNoteBytes/2+1)
		}},
		{"a process name beyond its bytes", func(body map[string]any) {
			row(body, "process", "matched")["name"] = strings.Repeat("é", names.MaxNameBytes/2+1)
		}},
		{"a note of another type", func(body map[string]any) { row(body, "process", "matched")["note"] = nil }},
		{"a process proof on a route", func(body map[string]any) { row(body, "route", "matched")["record"] = proof(body, "process") }},
		{"a route proof on a process entry", func(body map[string]any) { row(body, "process", "matched")["record"] = proof(body, "route") }},
		{"a process proof without a directory", func(body map[string]any) { delete(proof(body, "process"), "cwd") }},
		{"a process proof with an empty path", func(body map[string]any) { proof(body, "process")["executablePath"] = "" }},
		{"a process proof with a label", func(body map[string]any) { proof(body, "process")["displayLabel"] = "synthetic-label" }},
		{"a process proof with a timestamp", func(body map[string]any) { proof(body, "process")["observedAt"] = "2026-10-06T09:00:00Z" }},
		{"an unverified process entry with proof", func(body map[string]any) { row(body, "process", "unverified")["record"] = proof(body, "process") }},
		{"a matched process entry with candidates", func(body map[string]any) { row(body, "process", "matched")["candidateIds"] = []any{opaque("1")} }},
		{"a process without a directory with a key", func(body map[string]any) { target(body, opaque("3"))["key"] = opaque("a") }},
		{"a process without a directory with proof", func(body map[string]any) { target(body, opaque("3"))["record"] = proof(body, "process") }},
		{"a process target with a route proof", func(body map[string]any) { target(body, opaque("2"))["record"] = proof(body, "route") }},
		{"nameable with a reason", func(body map[string]any) { target(body, opaque("a"))["reason"] = "ambiguous" }},
		{"nameable without a binding", func(body map[string]any) { target(body, opaque("a"))["binding"] = nil }},
		{"nameable without proof", func(body map[string]any) { target(body, opaque("e"))["record"] = nil }},
		{"unnameable with a key", func(body map[string]any) { target(body, opaque("d"))["key"] = opaque("a") }},
		{"unnameable with proof", func(body map[string]any) { target(body, opaque("d"))["record"] = proof(body, "scheduled") }},
		{"unnameable with a name", func(body map[string]any) { target(body, opaque("d"))["nameId"] = strings.Repeat("1", 32) }},
		{"unnameable without a reason", func(body map[string]any) { target(body, opaque("d"))["reason"] = nil }},
		{"unknown target reason", func(body map[string]any) { target(body, opaque("d"))["reason"] = "private-error" }},
		{"target without currency", func(body map[string]any) { delete(target(body, opaque("a")), "current") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := envelope(setup)
			test.change(body)
			if check("NamesResponse", body) == nil {
				t.Fatal("invalid names envelope accepted by schema validator")
			}
		})
	}

	// What a process entry may hold validates: a name alone, a note alone, a
	// hidden choice alone or beside the others, and both texts at their bounds.
	for name, change := range map[string]func(map[string]any){
		"a name alone": func(row map[string]any) { row["note"] = "" },
		"a note alone": func(row map[string]any) { row["name"] = "" },
		"a hidden choice beside a name and a note": func(row map[string]any) { row["hidden"] = true },
		"a hidden choice alone":                    func(row map[string]any) { row["name"], row["note"], row["hidden"] = "", "", true },
		"both at their bytes": func(row map[string]any) {
			row["name"], row["note"] = strings.Repeat("a", names.MaxNameBytes), strings.Repeat("a", names.MaxNoteBytes)
		},
	} {
		body := envelope(setup)
		change(row(body, "process", "matched"))
		if err = check("NamesResponse", body); err != nil {
			t.Fatal(name, err)
		}
	}

	// The bounds are those of the names package: three kinds of 2,048 each.
	bounds := schemas["NamesResponse"].(map[string]any)["properties"].(map[string]any)
	entry := schemas["SavedName"].(map[string]any)["properties"].(map[string]any)
	if bounds["names"].(map[string]any)["maxItems"] != float64(6144) || entry["note"].(map[string]any)["x-max-utf8-bytes"] != float64(names.MaxNoteBytes) ||
		bounds["names"].(map[string]any)["maxItems"] != float64(len(names.Kinds)*names.MaxPerKind) || bounds["targets"].(map[string]any)["maxItems"] != float64(len(names.Kinds)*names.MaxTargetsPerKind) ||
		entry["name"].(map[string]any)["x-max-utf8-bytes"] != float64(names.MaxNameBytes) || entry["candidateIds"].(map[string]any)["maxItems"] != float64(names.MaxCandidateIDs) ||
		bounds["revision"].(map[string]any)["maximum"] != float64(names.MaxRevision) {
		t.Fatal("names bound drift")
	}

	// Every reason validates, as an unavailable store and, for an uncertain
	// write, beside the names that could be read back.
	for _, reason := range names.Reasons {
		body := envelope(newNamesSetup(t, names.Unavailable("synthetic-host", reason, true)))
		if body["available"] != false || body["reason"] != string(reason) {
			t.Fatal("the unavailable store does not serve its reason", reason)
		}
		if err = check("NamesResponse", body); err != nil {
			t.Fatal(reason, err)
		}
	}
	if body := envelope(newNamesSetup(t, nil)); body["reason"] != "disabled" || check("NamesResponse", body) != nil {
		t.Fatal("the disabled names envelope does not validate")
	}
	faults := &namesFaults{after: true}
	uncertain := newNamesSetup(t, names.Open(faults, "synthetic-host"))
	uncertain.observeRoutes(namesAt, nameRoute(opaque("e"), "synthetic.example", namesAt))
	if code, reason, _ := uncertain.edit(namesSavePath, saveMembers("route", opaque("e"), *uncertain.read(t).target(opaque("e")).Binding, "Forward", 0)); code != http.StatusServiceUnavailable || reason != "names-write-uncertain" {
		t.Fatal("the synthetic uncertain write was not reported", code, reason)
	}
	if body := envelope(uncertain); body["available"] != true || body["reason"] != "durability-uncertain" || len(body["names"].([]any)) != 1 || check("NamesResponse", body) != nil {
		t.Fatal("the envelope after an uncertain write does not validate")
	}

	// The answer to an accepted edit has a schema of its own: the envelope with
	// its subject. The answer of every route validates against it. The read
	// schema refuses it, so a client that knows only the read shape does not
	// take it for a confirmed envelope, and the edit schema refuses a read.
	post := func(path string, members map[string]any) map[string]any {
		t.Helper()
		data, _ := json.Marshal(members)
		w, _ := namesDo(setup.handler, "POST", namesOrigin+path, string(data), nil)
		var decoded map[string]any
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &decoded) != nil {
			t.Fatal("an edit was refused", path, w.Code, w.Body.String())
		}
		return decoded
	}
	listed := func(body map[string]any, nameID string) bool {
		for _, value := range body["names"].([]any) {
			if value.(map[string]any)["nameId"] == nameID {
				return true
			}
		}
		return false
	}
	forward := setup.read(t).named("Name <of> route")
	binding := *setup.read(t).target(opaque("e")).Binding
	edited := map[string]map[string]any{}
	edited["rename"] = post(namesSavePath, map[string]any{"nameId": forward.NameID, "name": "Renamed route", "ifRevision": forward.Revision})
	edited["reassociate"] = post(namesReassociatePath, map[string]any{"nameId": forward.NameID, "ifRevision": edited["rename"]["revision"], "recordId": opaque("e"), "expectedBinding": binding})
	edited["remove"] = post(namesRemovePath, map[string]any{"nameId": forward.NameID, "ifRevision": edited["rename"]["revision"]})
	edited["create"] = post(namesSavePath, saveMembers("route", opaque("e"), binding, "Created again", 0))
	for route, body := range edited {
		subject, isText := body["subject"].(string)
		if err = check("NamesEditResponse", body); err != nil || !isText {
			t.Fatal("the answer of an edit does not validate as an edit answer:", route, err)
		}
		if check("NamesResponse", body) == nil {
			t.Fatal("the read schema accepted an edit answer:", route)
		}
		switch route {
		case "remove":
			if subject != forward.NameID || listed(body, subject) {
				t.Fatal("a removal does not name the removed entry, or still lists it")
			}
		case "create":
			if subject == forward.NameID || !listed(body, subject) {
				t.Fatal("a create does not name the entry it made")
			}
		default:
			if subject != forward.NameID || !listed(body, subject) {
				t.Fatal("an edit does not name the entry it addressed:", route)
			}
		}
	}
	if check("NamesEditResponse", envelope(setup)) == nil {
		t.Fatal("the edit schema accepted a read answer")
	}
	for name, change := range map[string]func(map[string]any){
		"no subject":                  func(body map[string]any) { delete(body, "subject") },
		"a subject of another form":   func(body map[string]any) { body["subject"] = "first" },
		"a record ID as subject":      func(body map[string]any) { body["subject"] = opaque("a") },
		"a subject of another type":   func(body map[string]any) { body["subject"] = float64(1) },
		"subject as null":             func(body map[string]any) { body["subject"] = nil },
		"an unknown member":           func(body map[string]any) { body["removed"] = true },
		"an unavailable store":        func(body map[string]any) { body["available"] = false },
		"a store that takes no edit":  func(body map[string]any) { body["reason"] = "durability-uncertain" },
		"schema version of a rebuild": func(body map[string]any) { body["namesSchemaVersion"] = "3" },
	} {
		body := post(namesSavePath, map[string]any{"nameId": edited["create"]["subject"], "name": "Created again", "ifRevision": edited["create"]["revision"]})
		if check("NamesEditResponse", body) != nil {
			t.Fatal("the sample edit answer does not validate")
		}
		change(body)
		if check("NamesEditResponse", body) == nil {
			t.Fatal("an invalid edit answer was accepted by the schema validator:", name)
		}
	}
	subject := schemas["NamesEditResponse"].(map[string]any)["properties"].(map[string]any)["subject"].(map[string]any)
	if subject["pattern"] != nameIDPattern.String() || schemas["NamesResponse"].(map[string]any)["properties"].(map[string]any)["subject"] != nil {
		t.Fatal("the subject is not a name ID of edit answers alone")
	}

	// The request schemas and the handler agree on what a request is: the
	// handler answers 400 exactly for the bodies the schema refuses.
	nameID := strings.Repeat("1", 32)
	create := fmt.Sprintf(`{"kind":"scheduled","recordId":%q,"expectedBinding":%q,"name":"Nightly sync","ifRevision":0}`, opaque("f"), opaque("0"))
	settings := fmt.Sprintf(`{"kind":"process","recordId":%q,"expectedBinding":%q,"name":"VPN client","note":"A note","hidden":false,"ifRevision":0}`, opaque("f"), opaque("0"))
	for _, test := range []struct {
		name, path, schema, body string
		valid                    bool
	}{
		{"create", namesSavePath, "NamesSaveRequest", create, true},
		{"rename", namesSavePath, "NamesSaveRequest", `{"nameId":"` + nameID + `","name":"Nightly sync","ifRevision":9007199254740991}`, true},
		{"remove", namesRemovePath, "NamesRemoveRequest", `{"nameId":"` + nameID + `","ifRevision":1}`, true},
		{"reassociate", namesReassociatePath, "NamesReassociateRequest", `{"nameId":"` + nameID + `","ifRevision":1,"recordId":"` + opaque("f") + `","expectedBinding":"` + opaque("0") + `"}`, true},
		{"process create", namesSavePath, "NamesSaveRequest", settings, true},
		{"process create with a note alone", namesSavePath, "NamesSaveRequest", strings.Replace(settings, `"VPN client"`, `""`, 1), true},
		{"process settings by ID", namesSavePath, "NamesSaveRequest", `{"nameId":"` + nameID + `","name":"","note":"A note","hidden":false,"ifRevision":1}`, true},
		{"process create with a hidden choice", namesSavePath, "NamesSaveRequest", strings.Replace(settings, `"hidden":false`, `"hidden":true`, 1), true},
		{"process create with a hidden choice alone", namesSavePath, "NamesSaveRequest", strings.Replace(strings.Replace(settings, `"VPN client"`, `""`, 1), `"note":"A note","hidden":false`, `"note":"","hidden":true`, 1), true},
		{"process settings by ID with a hidden choice", namesSavePath, "NamesSaveRequest", `{"nameId":"` + nameID + `","name":"VPN client","note":"","hidden":true,"ifRevision":1}`, true},
		{"process create without a hidden choice", namesSavePath, "NamesSaveRequest", strings.Replace(settings, `,"hidden":false`, "", 1), false},
		{"process create with hidden as a string", namesSavePath, "NamesSaveRequest", strings.Replace(settings, `"hidden":false`, `"hidden":"false"`, 1), false},
		{"process create with hidden as a number", namesSavePath, "NamesSaveRequest", strings.Replace(settings, `"hidden":false`, `"hidden":0`, 1), false},
		{"process create with hidden as null", namesSavePath, "NamesSaveRequest", strings.Replace(settings, `"hidden":false`, `"hidden":null`, 1), false},
		{"process create with hidden in place of the note", namesSavePath, "NamesSaveRequest", strings.Replace(settings, `"note":"A note",`, "", 1), false},
		{"process settings by ID without a hidden choice", namesSavePath, "NamesSaveRequest", `{"nameId":"` + nameID + `","name":"VPN client","note":"A note","ifRevision":1}`, false},
		{"process settings by ID with hidden as a string", namesSavePath, "NamesSaveRequest", `{"nameId":"` + nameID + `","name":"VPN client","note":"","hidden":"true","ifRevision":1}`, false},
		{"process settings by ID with hidden as a number", namesSavePath, "NamesSaveRequest", `{"nameId":"` + nameID + `","name":"VPN client","note":"","hidden":1,"ifRevision":1}`, false},
		{"a hidden choice for a scheduled create", namesSavePath, "NamesSaveRequest", strings.Replace(create, `"ifRevision":0`, `"hidden":false,"ifRevision":0`, 1), false},
		{"a hidden choice for a rename", namesSavePath, "NamesSaveRequest", `{"nameId":"` + nameID + `","name":"Nightly sync","hidden":true,"ifRevision":1}`, false},
		{"process create with a note of another type", namesSavePath, "NamesSaveRequest", strings.Replace(settings, `"note":"A note"`, `"note":7`, 1), false},
		{"process create with a name ID", namesSavePath, "NamesSaveRequest", strings.Replace(settings, `"ifRevision":0`, `"ifRevision":1,"nameId":"`+nameID+`"`, 1), false},
		{"a note for a scheduled create", namesSavePath, "NamesSaveRequest", strings.Replace(create, `"ifRevision":0`, `"note":"A note","ifRevision":0`, 1), false},
		{"a note for a create of an unknown kind", namesSavePath, "NamesSaveRequest", strings.Replace(settings, `"process"`, `"container"`, 1), false},
		{"process settings by ID at revision zero", namesSavePath, "NamesSaveRequest", `{"nameId":"` + nameID + `","name":"VPN client","note":"","hidden":false,"ifRevision":0}`, false},
		{"process settings by ID with a record", namesSavePath, "NamesSaveRequest", `{"nameId":"` + nameID + `","name":"VPN client","note":"","hidden":false,"ifRevision":1,"recordId":"` + opaque("f") + `"}`, false},
		{"create with an unknown member", namesSavePath, "NamesSaveRequest", strings.Replace(create, `"ifRevision":0`, `"ifRevision":0,"force":true`, 1), false},
		{"create with a name ID", namesSavePath, "NamesSaveRequest", strings.Replace(create, `"ifRevision":0`, `"ifRevision":1,"nameId":"`+nameID+`"`, 1), false},
		{"create with a negative revision", namesSavePath, "NamesSaveRequest", strings.Replace(create, `"ifRevision":0`, `"ifRevision":-1`, 1), false},
		{"create of an unknown kind", namesSavePath, "NamesSaveRequest", strings.Replace(create, "scheduled", "process", 1), false},
		{"create for a record ID that is none", namesSavePath, "NamesSaveRequest", strings.Replace(create, opaque("f"), "synthetic.sync.plist", 1), false},
		{"create with a name of another type", namesSavePath, "NamesSaveRequest", strings.Replace(create, `"Nightly sync"`, `7`, 1), false},
		{"rename with revision zero", namesSavePath, "NamesSaveRequest", `{"nameId":"` + nameID + `","name":"Nightly sync","ifRevision":0}`, false},
		{"rename by a name ID that is none", namesSavePath, "NamesSaveRequest", `{"nameId":"first","name":"Nightly sync","ifRevision":1}`, false},
		{"remove with revision zero", namesRemovePath, "NamesRemoveRequest", `{"nameId":"` + nameID + `","ifRevision":0}`, false},
		{"remove with an unsafe revision", namesRemovePath, "NamesRemoveRequest", `{"nameId":"` + nameID + `","ifRevision":9007199254740992}`, false},
		{"remove with a record", namesRemovePath, "NamesRemoveRequest", `{"nameId":"` + nameID + `","ifRevision":1,"recordId":"` + opaque("f") + `"}`, false},
		{"reassociate without a binding", namesReassociatePath, "NamesReassociateRequest", `{"nameId":"` + nameID + `","ifRevision":1,"recordId":"` + opaque("f") + `"}`, false},
		{"reassociate with a kind", namesReassociatePath, "NamesReassociateRequest", `{"nameId":"` + nameID + `","ifRevision":1,"recordId":"` + opaque("f") + `","expectedBinding":"` + opaque("0") + `","kind":"route"}`, false},
	} {
		t.Run("request "+test.name, func(t *testing.T) {
			var decoded any
			if err := json.Unmarshal([]byte(test.body), &decoded); err != nil {
				t.Fatal(err)
			}
			if (check(test.schema, decoded) == nil) != test.valid {
				t.Fatal("the request schema disagrees with the sample")
			}
			w, _ := namesDo(setup.handler, "POST", namesOrigin+test.path, test.body, nil)
			if (w.Code != http.StatusBadRequest) != test.valid || (test.valid && w.Code != http.StatusConflict) {
				t.Fatal("the handler disagrees with the request schema", w.Code, w.Body.String())
			}
		})
	}
}

func TestOpenAPIRouteMethodParityRequiredFieldsAndIDPatterns(t *testing.T) {
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	servers := doc["servers"].([]any)
	portDefault := servers[0].(map[string]any)["variables"].(map[string]any)["port"].(map[string]any)["default"]
	if portDefault != "3140" {
		t.Fatalf("unexpected default OpenAPI server port: got %v, want 3140", portDefault)
	}
	infoDesc := doc["info"].(map[string]any)["description"].(string)
	if strings.Contains(infoDesc, "Python") || !strings.Contains(infoDesc, "agent-artifacts") {
		t.Fatalf("stale info.description: %s", infoDesc)
	}

	paths := doc["paths"].(map[string]any)
	wantRoutes := map[string][]string{
		"/healthz":              {"get"},
		"/api/v1/snapshot":      {"get"},
		"/api/v1/sources":       {"get"},
		"/api/v1/history":       {"get"},
		namesPath:               {"get"},
		namesSavePath:           {"post"},
		namesRemovePath:         {"post"},
		namesReassociatePath:    {"post"},
		artifactsPath:           {"get"},
		artifactsScanStatusPath: {"get"},
		artifactsConfigPath:     {"get"},
		artifactsConfigSavePath: {"post"},
		artifactsScanPath:       {"post"},
		artifactsDecidePath:     {"post"},
		artifactsPurgePath:      {"post"},
		artifactsBundlesPath + "{bundleId}/members":       {"get"},
		artifactsPreviewPath + "{bundleId}/{memberIndex}": {"get"},
		workPath:                      {"get"},
		controlsPath:                  {"get", "post"},
		workPreferencesPath:           {"get"},
		workPreferencesSavePath:       {"post"},
		servicesSettingsPath:          {"get"},
		servicesSettingsSavePath:      {"post"},
		workThumbnailsPath + "{name}": {"get"},
		coversPath:                    {"get", "post"},
		setupPath:                     {"get"},
		setupRuntimePath:              {"get"},
		workOrganizationPath:          {"get"},
		workRefreshPath:               {"post"},
		authBootstrapAPIPath:          {"post"},
		authClaimAPIPath:              {"post"},
		authLogoutAPIPath:             {"post"},
		authChallengeAPIPath:          {"post"},
		authResumeAPIPath:             {"post"},
		authRevokeAllAPIPath:          {"post"},
		authBootstrapWebPath:          {"get"},
	}
	for route := range setupRoutes {
		wantRoutes[route] = []string{"post"}
	}
	if len(paths) != len(wantRoutes) {
		t.Fatalf("route count drift: got %d, want %d", len(paths), len(wantRoutes))
	}
	for route, wantMethods := range wantRoutes {
		raw, ok := paths[route]
		if !ok {
			t.Fatalf("missing OpenAPI route %s", route)
		}
		methods := raw.(map[string]any)
		gotMethods := make([]string, 0, len(methods))
		for m := range methods {
			gotMethods = append(gotMethods, m)
		}
		slices.Sort(gotMethods)
		slices.Sort(wantMethods)
		if !slices.Equal(gotMethods, wantMethods) {
			t.Fatalf("route %s methods drift: got %v, want %v", route, gotMethods, wantMethods)
		}
		if postRaw, hasPost := methods["post"]; hasPost {
			post := postRaw.(map[string]any)
			params, _ := post["parameters"].([]any)
			hasOrigin := false
			for _, p := range params {
				pm := p.(map[string]any)
				if pm["name"] == "Origin" && pm["in"] == "header" && pm["required"] == true {
					hasOrigin = true
				}
			}
			if !hasOrigin {
				t.Fatalf("POST %s missing required Origin header parameter", route)
			}
		}
	}

	// Verify 500 encoding-failed responses on Handler.write / Handler.history routes.
	no500 := map[string]bool{
		"get " + workThumbnailsPath + "{name}": true,
		"get " + setupRuntimePath:              true,
		"post " + namesSavePath:                true,
		"post " + namesRemovePath:              true,
		"post " + namesReassociatePath:         true,
	}
	for route, methodsRaw := range paths {
		for method, opRaw := range methodsRaw.(map[string]any) {
			op := opRaw.(map[string]any)
			resps := op["responses"].(map[string]any)
			_, has500 := resps["500"]
			want500 := !no500[method+" "+route]
			if has500 != want500 {
				t.Fatalf("%s %s 500 response drift: got %t, want %t", strings.ToUpper(method), route, has500, want500)
			}
			if method == "get" && strings.HasPrefix(route, "/api/") && route != workThumbnailsPath+"{name}" {
				if _, has400 := resps["400"]; !has400 {
					t.Fatalf("GET %s missing 400 response in OpenAPI", route)
				}
				if desc, _ := op["description"].(string); strings.Contains(strings.ToLower(desc), "query is ignored") {
					t.Fatalf("GET %s description still claims a query is ignored: %s", route, desc)
				}
			}
		}
	}

	// Verify SetupBinding.required includes "main".
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	bindingReq := schemas["SetupBinding"].(map[string]any)["required"].([]any)
	if !slices.Contains(bindingReq, any("main")) {
		t.Fatalf("SetupBinding.required missing 'main': %v", bindingReq)
	}

	// Verify /api/v1/setup/checkouts/main 422 and /api/v1/setup/runtime 503 descriptions.
	main422 := paths[setupMainPath].(map[string]any)["post"].(map[string]any)["responses"].(map[string]any)["422"].(map[string]any)["description"].(string)
	for _, code := range []string{"binding-unknown", "binding-retired", "record-absent"} {
		if !strings.Contains(main422, code) {
			t.Fatalf("setup/checkouts/main 422 missing %s: %s", code, main422)
		}
	}
	runtime503 := paths[setupRuntimePath].(map[string]any)["get"].(map[string]any)["responses"].(map[string]any)["503"].(map[string]any)["description"].(string)
	for _, code := range []string{"runtime-unavailable", "response-limit"} {
		if !strings.Contains(runtime503, code) {
			t.Fatalf("setup/runtime 503 missing %s: %s", code, runtime503)
		}
	}

	// Verify Project and ControlsState descriptions.
	projProps := schemas["Project"].(map[string]any)["properties"].(map[string]any)
	stateReasonDesc := projProps["stateReason"].(map[string]any)["description"].(string)
	for _, code := range []string{"global-overrides-unsupported", "global-directory-incomplete", "global-directory-unavailable", "global-directory-changed"} {
		if !strings.Contains(stateReasonDesc, code) {
			t.Fatalf("Project.stateReason missing %s", code)
		}
	}
	reportedStateDesc := projProps["reportedState"].(map[string]any)["description"].(string)
	if !strings.Contains(reportedStateDesc, "1.25.6") {
		t.Fatalf("Project.reportedState missing 1.25.6: %s", reportedStateDesc)
	}
	controlsDesc := schemas["ControlsState"].(map[string]any)["description"].(string)
	if strings.Contains(controlsDesc, "never stops") {
		t.Fatalf("stale ControlsState description: %s", controlsDesc)
	}

	// Verify all setupstore.ValidID prefixes use the strict base64url 128-bit pattern.
	prefixes := []string{setupstore.PrefixRoot, setupstore.PrefixProducer, setupstore.PrefixBinding, setupstore.PrefixNamespace, setupstore.PrefixCandidate, setupstore.PrefixPreview}
	seenPatterns := 0
	var walk func(node any, path string)
	walk = func(node any, at string) {
		switch v := node.(type) {
		case map[string]any:
			if pat, ok := v["pattern"].(string); ok {
				for _, prefix := range prefixes {
					if strings.HasPrefix(pat, "^"+prefix) {
						want := "^" + prefix + "[A-Za-z0-9_-]{21}[AQgw]$"
						if pat != want {
							t.Fatalf("ID pattern drift at %s: got %q, want %q", at, pat, want)
						}
						re := regexp.MustCompile(pat)
						validID := prefix + "AAAAAAAAAAAAAAAAAAAAAA"
						invalidID := prefix + "AAAAAAAAAAAAAAAAAAAAAB"
						if !re.MatchString(validID) || !setupstore.ValidID(prefix, validID) {
							t.Fatalf("valid ID rejected at %s", at)
						}
						if re.MatchString(invalidID) || setupstore.ValidID(prefix, invalidID) {
							t.Fatalf("non-canonical base64url ID accepted at %s", at)
						}
						seenPatterns++
					}
				}
			}
			for k, child := range v {
				walk(child, at+"."+k)
			}
		case []any:
			for i, child := range v {
				walk(child, fmt.Sprintf("%s[%d]", at, i))
			}
		}
	}
	walk(doc, "$")
	if seenPatterns < 30 {
		t.Fatalf("expected at least 30 setupstore ID patterns in OpenAPI, checked %d", seenPatterns)
	}
}

func TestOpenAPIArtifactPreviewContract(t *testing.T) {
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal("invalid OpenAPI")
	}
	paths := doc["paths"].(map[string]any)
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)

	route := paths[artifactsPreviewPath+"{bundleId}/{memberIndex}"].(map[string]any)
	if len(route) != 1 || route["get"] == nil {
		t.Fatal("artifact preview route must expose GET only")
	}
	get := route["get"].(map[string]any)
	params := get["parameters"].([]any)
	if len(params) != 3 {
		t.Fatalf("expected 3 preview parameters, got %d", len(params))
	}
	modeParam := params[2].(map[string]any)
	if modeParam["name"] != "mode" || modeParam["in"] != "query" || modeParam["required"] != true {
		t.Fatalf("mode query parameter drift: %+v", modeParam)
	}
	if !reflect.DeepEqual(modeParam["schema"].(map[string]any)["enum"], []any{"thumb", "image", "text"}) {
		t.Fatalf("mode enum drift: %+v", modeParam["schema"])
	}

	resps := get["responses"].(map[string]any)
	for _, code := range []string{"200", "400", "401", "403", "404", "405", "409", "413", "415", "500", "503"} {
		if resps[code] == nil {
			t.Fatalf("artifact preview missing %s response", code)
		}
	}
	content200 := resps["200"].(map[string]any)["content"].(map[string]any)
	for _, ct := range []string{"image/png", "image/jpeg", "image/gif", "application/json"} {
		if content200[ct] == nil {
			t.Fatalf("artifact preview 200 missing content type %s", ct)
		}
	}
	if content200["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"] != "#/components/schemas/ArtifactPreviewTextResponse" {
		t.Fatal("artifact preview JSON schema ref drift")
	}

	sample := artifacts.PreviewText{
		Schema:     artifacts.PreviewTextSchema,
		Lines:      []string{"#!/bin/sh", "echo ok"},
		Truncated:  true,
		TotalBytes: 14203,
		LineCount:  2,
	}
	encoded, err := json.Marshal(sample)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	schema := schemas["ArtifactPreviewTextResponse"].(map[string]any)
	if err := validateSchema(schema, decoded, schemas, "ArtifactPreviewTextResponse"); err != nil {
		t.Fatalf("valid text preview rejected: %v", err)
	}

	for name, mutate := range map[string]func(map[string]any){
		"wrong schema":    func(m map[string]any) { m["schema"] = "aid.artifact-preview-text/v2" },
		"too many lines":  func(m map[string]any) { m["lines"] = make([]any, 41) },
		"lineCount bound": func(m map[string]any) { m["lineCount"] = float64(41) },
		"negative bytes":  func(m map[string]any) { m["totalBytes"] = float64(-1) },
		"extra field":     func(m map[string]any) { m["path"] = "/private/file" },
		"missing field":   func(m map[string]any) { delete(m, "truncated") },
	} {
		t.Run(name, func(t *testing.T) {
			var copyMap map[string]any
			_ = json.Unmarshal(encoded, &copyMap)
			mutate(copyMap)
			if validateSchema(schema, copyMap, schemas, "ArtifactPreviewTextResponse") == nil {
				t.Fatalf("invalid text preview accepted for %s", name)
			}
		})
	}
}
