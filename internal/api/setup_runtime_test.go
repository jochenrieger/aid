package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/catalogueworker"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/work"
)

func TestRuntimeRouteExactShapeAuthenticationAndBounds(t *testing.T) {
	h, _ := newHandler(t)
	calls := 0
	value := SetupRuntime{Schema: SetupRuntimeSchema, Mode: setupstore.ModeNone, CatalogueContext: optional(work.NoneContext()), RegistrationConfirmed: true}
	h.config.SetupRuntime = func() SetupRuntime { calls++; return value }
	for _, c := range []struct {
		method, path, token, body string
		code                      int
	}{
		{"GET", setupRuntimePath, "", "", 401}, {"GET", setupRuntimePath, syntheticToken, "", 200}, {"GET", setupRuntimePath + "?", syntheticToken, "", 400}, {"GET", setupRuntimePath + "?x=1", syntheticToken, "", 400}, {"GET", setupRuntimePath, syntheticToken, "{}", 400}, {"GET", setupRuntimePath, syntheticToken, " ", 400}, {"POST", setupRuntimePath, syntheticToken, "", 405}, {"HEAD", setupRuntimePath, syntheticToken, "", 405},
	} {
		r := httptest.NewRequest(c.method, "http://127.0.0.1:8123"+c.path, strings.NewReader(c.body))
		if c.token != "" {
			r.Header.Set("Authorization", "Bearer "+c.token)
		}
		w := httptest.NewRecorder()
		before := calls
		h.ServeHTTP(w, r)
		if w.Code != c.code {
			t.Fatal(c, w.Code, w.Body.String())
		}
		if c.code != 200 {
			if calls != before {
				t.Fatal("refusal consulted running state")
			}
			continue
		}
		if w.Body.Len() > SetupRuntimeLimit || !controlsSecure(w) {
			t.Fatal("runtime bounds/headers")
		}
		var members map[string]any
		if json.Unmarshal(w.Body.Bytes(), &members) != nil || len(members) != 7 || members["registrationConfirmed"] != true || members["workerOwned"] != false || members["producerId"] != nil || members["registrationDigest"] != nil || members["catalogueContext"] != work.NoneContext() {
			t.Fatal("runtime shape", members)
		}
		_, schemas := workSchemas(t)
		if err := validateSchema(schemas["SetupRuntimeResponse"].(map[string]any), members, schemas, "runtime"); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatal(calls)
	}
	// Unavailable implementations and malformed injected states never look ready.
	h.config.SetupRuntime = nil
	if w := request(h, "GET", setupRuntimePath, "127.0.0.1:8123", "", syntheticToken); w.Code != 503 {
		t.Fatal(w.Code)
	}
	h.config.SetupRuntime = func() SetupRuntime { v := value; v.CatalogueContext = optional("RAW/private/path"); return v }
	if w := request(h, "GET", setupRuntimePath, "127.0.0.1:8123", "", syntheticToken); w.Code != 503 || strings.Contains(w.Body.String(), "RAW") {
		t.Fatal("unsafe runtime proof", w.Body.String())
	}
	paths, _ := workSchemas(t)
	route := paths[setupRuntimePath].(map[string]any)
	get := route["get"].(map[string]any)
	if len(route) != 1 || get["requestBody"] != nil || get["parameters"] != nil || get["operationId"] != "setupRuntime" || get["security"] == nil {
		t.Fatal("runtime route schema drift")
	}
}
func TestRuntimeSchemaClosedAndCanonical(t *testing.T) {
	id := "pr_AAAAAAAAAAAAAAAAAAAAAA"
	for _, v := range []SetupRuntime{
		{Schema: SetupRuntimeSchema, Mode: "none", CatalogueContext: optional(work.NoneContext()), RegistrationConfirmed: true},
		{Schema: SetupRuntimeSchema, Mode: "external", CatalogueContext: optional(fixtureSourceContext)},
		{Schema: SetupRuntimeSchema, Mode: "external", ProducerID: &id, RegistrationDigest: optional(fixtureSourceContext), CatalogueContext: optional(fixtureSourceContext), RegistrationConfirmed: true},
		{Schema: SetupRuntimeSchema, Mode: "bundled", ProducerID: &id, RegistrationDigest: optional(fixtureSourceContext), CatalogueContext: optional(fixtureSourceContext), RegistrationConfirmed: true, WorkerOwned: true},
	} {
		if !validRuntime(v) {
			t.Fatal(v)
		}
	}
	_, schemas := workSchemas(t)
	schema := schemas["SetupRuntimeResponse"].(map[string]any)
	data, _ := json.Marshal(SetupRuntime{Schema: SetupRuntimeSchema, Mode: "none", CatalogueContext: optional(work.NoneContext())})
	var members map[string]any
	json.Unmarshal(data, &members)
	members["unknown"] = false
	if validateSchema(schema, members, schemas, "runtime") == nil {
		t.Fatal("runtime schema allows unknown")
	}
	delete(members, "unknown")
	for key := range members {
		copy := map[string]any{}
		for k, v := range members {
			copy[k] = v
		}
		delete(copy, key)
		if validateSchema(schema, copy, schemas, "runtime") == nil {
			t.Fatal("runtime schema allows missing", key)
		}
	}
	for _, bad := range []string{"pr_abcdefghijklmnopqrstuv", id + "A", "pr_AAAAAAAAAAAAAAAAAAAAAB"} {
		members["producerId"] = bad
		if validateSchema(schema, members, schemas, "runtime") == nil {
			t.Fatal("noncanonical runtime producer", bad)
		}
	}
}
func TestRuntimeNoneDurableConfirmationAndClose(t *testing.T) {
	if !platform.Supported() {
		t.Skip("live constructor unsupported")
	}
	cfg := ApplicationConfig{StateDirectory: privateTemp(t), CatalogueMode: "none", Assets: fstest.MapFS{"index.html": {Data: []byte("ok")}}, History: "off"}
	a, err := NewApplication(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	got := a.RuntimeStatus()
	if !got.RegistrationConfirmed || got.CatalogueContext == nil || *got.CatalogueContext != work.NoneContext() || got.WorkerOwned || got.ProducerID != nil || got.RegistrationDigest != nil {
		t.Fatal(got)
	}
	a.Close()
	got = a.RuntimeStatus()
	if got.RegistrationConfirmed || got.CatalogueContext != nil || got.WorkerOwned {
		t.Fatal("closed none ready", got)
	}
	// An earlier persisted none value is not evidence for a fresh failed confirmation.
	b := &Application{running: setupstore.Running{Mode: "none"}, Work: work.New(work.Config{})}
	t.Cleanup(b.Close)
	if got := b.RuntimeStatus(); got.RegistrationConfirmed || got.CatalogueContext == nil {
		t.Fatal("persisted state manufactured confirmation", got)
	}
}
func TestRuntimeBundledHeldSelectionWorkerAndDrift(t *testing.T) {
	cfg := catalogueApplicationConfig(t)
	worker := newHeldCatalogue()
	cfg.openCatalogue = func(context.Context, catalogueworker.Config) (catalogueLifecycle, error) { return worker, nil }
	a, err := NewApplication(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { close(worker.release); a.Close() })
	before := a.RuntimeStatus()
	if before.Mode != "bundled" || !before.RegistrationConfirmed || before.WorkerOwned || before.ProducerID == nil || before.RegistrationDigest == nil || *before.RegistrationDigest != a.selection.Digest() || before.CatalogueContext == nil {
		t.Fatal("pre-first-projection proof", before)
	}
	a.catalogue.Start(t.Context())
	awaitCatalogue(t, worker.started)
	ready := a.RuntimeStatus()
	if !ready.WorkerOwned || ready.CatalogueContext == nil {
		t.Fatal("live worker not owned", ready)
	}
	dir := cfg.Work.Directory
	if err = os.Rename(dir, dir+"-held"); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	refused := a.RuntimeStatus()
	if refused.WorkerOwned || refused.RegistrationConfirmed || refused.CatalogueContext != nil {
		t.Fatal("drift ready", refused)
	}
	awaitCatalogue(t, worker.canceled)
	os.Remove(dir)
	if err = os.Rename(dir+"-held", dir); err != nil {
		t.Fatal(err)
	}
	if restored := a.RuntimeStatus(); restored.WorkerOwned || restored.CatalogueContext != nil || restored.RegistrationConfirmed {
		t.Fatal("restored path ready", restored)
	}
}
func TestRuntimeExternalFrozenAndLegacy(t *testing.T) {
	reader, _ := platform.SystemDirectoryReader()
	if reader == nil {
		t.Skip("native source proof unavailable")
	}
	base := privateTemp(t)
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(base, "external")
	if err := os.Mkdir(external, 0700); err != nil {
		t.Fatal(err)
	}
	service := work.New(work.Config{Directory: external, DirectoryReader: reader})
	defer service.Close()
	a := &Application{running: setupstore.Running{Mode: "external", CatalogueDirectory: external}, Work: service}
	legacy := a.RuntimeStatus()
	if legacy.Mode != "external" || legacy.CatalogueContext == nil || legacy.RegistrationConfirmed || legacy.WorkerOwned || legacy.ProducerID != nil || legacy.RegistrationDigest != nil {
		t.Fatal("legacy manufactured frozen proof", legacy)
	}
	// Prepare only authored temp state with native evidence; the worker is never opened.
	stateDir := filepath.Join(base, "state")
	if err := os.Mkdir(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	d, o := reader.OpenRoot(t.Context(), external)
	if o != platform.Found {
		t.Fatal(o)
	}
	i, o := d.(platform.CatalogueDirectory).Identity()
	d.Close()
	if o != platform.Found {
		t.Fatal(o)
	}
	evidence := setupstore.Evidence{Device: i.Device, Inode: i.Inode, Birth: i.Birth.UTC().Format(time.RFC3339Nano)}
	id, _ := setupstore.NewID(setupstore.PrefixProducer)
	desired := setupstore.Provider{Mode: "external", ProducerID: &id, CatalogueDirectory: &external, CatalogueEvidence: &evidence, StagedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	selection, _, err := catalogueprovider.Prepare(t.Context(), catalogueprovider.Expectations{HostID: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", StateDirectory: stateDir, ProducerID: id}, desired, nil, catalogueprovider.FilesystemDependencies{Reader: reader})
	if err != nil {
		t.Fatal(err)
	}
	defer selection.Close()
	a.selection = selection
	a.registrationConfirmed = true
	frozen := a.RuntimeStatus()
	if !frozen.RegistrationConfirmed || frozen.WorkerOwned || frozen.ProducerID == nil || *frozen.ProducerID != id || frozen.RegistrationDigest == nil || *frozen.RegistrationDigest != selection.Digest() || *frozen.CatalogueContext != *legacy.CatalogueContext {
		t.Fatal(frozen)
	}
	selection.Close()
	if got := a.RuntimeStatus(); got.RegistrationConfirmed || got.CatalogueContext != nil {
		t.Fatal("closed selection ready", got)
	}
}
