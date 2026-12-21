package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/work"
)

const zeroConfigVirtualRoot = "/synthetic-workspace"

type zeroConfigTestPlatform struct {
	setupstore.Platform
	realBase string
}

func (p zeroConfigTestPlatform) mapPath(s string) string {
	if s == zeroConfigVirtualRoot {
		return p.realBase
	}
	if strings.HasPrefix(s, zeroConfigVirtualRoot+"/") {
		return filepath.Join(p.realBase, strings.TrimPrefix(s, zeroConfigVirtualRoot+"/"))
	}
	return s
}

func (p zeroConfigTestPlatform) Inspect(s string) (setupstore.Proof, error) {
	return p.Platform.Inspect(p.mapPath(s))
}

func (p zeroConfigTestPlatform) List(s string, expect setupstore.Evidence, limit int) ([]setupstore.Child, bool, error) {
	return p.Platform.List(p.mapPath(s), expect, limit)
}

func (p zeroConfigTestPlatform) InspectMarkers(s string) (setupstore.Proof, bool, bool, error) {
	return p.Platform.InspectMarkers(p.mapPath(s))
}

type zeroConfigTestReader struct {
	platform.DirectoryReader
	realBase string
}

func (r zeroConfigTestReader) OpenRoot(ctx context.Context, s string) (platform.Directory, platform.Outcome) {
	if s == zeroConfigVirtualRoot {
		s = r.realBase
	} else if strings.HasPrefix(s, zeroConfigVirtualRoot+"/") {
		s = filepath.Join(r.realBase, strings.TrimPrefix(s, zeroConfigVirtualRoot+"/"))
	}
	return r.DirectoryReader.OpenRoot(ctx, s)
}

func runGitForTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestZeroConfigDynamicActivationMultiRootAndRestartResume(t *testing.T) {
	if !platform.Supported() {
		t.Skip("live zero-config test requires supported platform")
	}
	nativeReader, reason := platform.SystemDirectoryReader()
	if nativeReader == nil {
		t.Skip(reason)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary unavailable")
	}

	stateDir := privateTemp(t)
	wsBase, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realWS1 := filepath.Join(wsBase, "ws-one")
	realWS2 := filepath.Join(wsBase, "ws-two")
	if err := os.MkdirAll(realWS1, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(realWS2, 0755); err != nil {
		t.Fatal(err)
	}
	ws1 := zeroConfigVirtualRoot + "/ws-one"
	ws2 := zeroConfigVirtualRoot + "/ws-two"

	// Build a realistic Git repo with NO PROJECT.yml, plus linked worktree,
	// README H1 + summary, package.json, Makefile, and .ddev/config.yaml.
	repo1 := filepath.Join(realWS1, "alpha-app")
	if err := os.MkdirAll(repo1, 0755); err != nil {
		t.Fatal(err)
	}
	runGitForTest(t, repo1, "init", "-b", "main")
	writeTestFile(t, filepath.Join(repo1, "README.md"), "# Alpha Web App\n\nA fast standalone web application.\n")
	writeTestFile(t, filepath.Join(repo1, "package.json"), `{"name":"alpha-app","scripts":{"dev":"vite"}}`)
	writeTestFile(t, filepath.Join(repo1, "pnpm-lock.yaml"), "lockfileVersion: '9.0'\n")
	writeTestFile(t, filepath.Join(repo1, "Makefile"), "run:\n\t@echo running\n")
	writeTestFile(t, filepath.Join(repo1, ".ddev", "config.yaml"), "name: alpha-app\n")
	runGitForTest(t, repo1, "add", ".")
	runGitForTest(t, repo1, "commit", "-m", "initial")

	wt1 := filepath.Join(realWS1, "alpha-app-wt")
	runGitForTest(t, repo1, "worktree", "add", "-b", "feat/ui", wt1)
	// Use a relative gitdir pointer so it stays confined under the virtual root.
	writeTestFile(t, filepath.Join(wt1, ".git"), "gitdir: ../alpha-app/.git/worktrees/alpha-app-wt\n")

	// Non-Git folder inside ws1.
	notesDir := filepath.Join(realWS1, "design-notes")
	writeTestFile(t, filepath.Join(notesDir, "README.md"), "# Design Notes\n\nStandalone folder without git.\n")

	// Second workspace folder with its own Git repo.
	repo2 := filepath.Join(realWS2, "beta-tool")
	if err := os.MkdirAll(repo2, 0755); err != nil {
		t.Fatal(err)
	}
	runGitForTest(t, repo2, "init", "-b", "main")
	writeTestFile(t, filepath.Join(repo2, "README.md"), "# Beta Tool\n\nSecond workspace repository.\n")
	runGitForTest(t, repo2, "add", ".")
	runGitForTest(t, repo2, "commit", "-m", "initial")

	testPlatform := zeroConfigTestPlatform{Platform: setupstore.SystemPlatform(), realBase: wsBase}
	testReader := zeroConfigTestReader{DirectoryReader: nativeReader, realBase: wsBase}

	// Start dashboard in default zero-config mode ("none").
	peer := control.NewFixture(controlsSample().Enrollments[:1])
	cfg := ApplicationConfig{
		Controls:       peer,
		StateDirectory: stateDir,
		CatalogueMode:  "none",
		Assets:         fstest.MapFS{"index.html": {Data: []byte("ok")}},
		History:        "off",
		setupConfig: func(c setupstore.Config) setupstore.Config {
			c.Platform = testPlatform
			c.Policy = setupstore.Policy{StateDirectory: stateDir}
			return c
		},
		catalogueDependencies: catalogueprovider.FilesystemDependencies{
			Reader: testReader,
		},
	}
	app, err := NewApplication(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	tokenBytes, err := os.ReadFile(app.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(tokenBytes))

	doJSON := func(a *Application, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var payload []byte
		if body != nil {
			var err error
			payload, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		host := strings.TrimPrefix(a.URL, "http://")
		req := httptest.NewRequest(method, a.URL+path, bytes.NewReader(payload))
		req.Host = host
		req.Header.Set("Authorization", "Bearer "+token)
		if method == http.MethodPost {
			req.Header.Set("Origin", a.URL)
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		a.server.Handler.ServeHTTP(rec, req)
		return rec
	}

	// Initially in mode "none".
	rt0 := app.RuntimeStatus()
	if rt0.Mode != "none" || !rt0.RegistrationConfirmed || rt0.WorkerOwned {
		t.Fatalf("unexpected initial runtime: %+v", rt0)
	}

	// An explicit choice of none survives adding a workspace.
	noneCfg := cfg
	noneCfg.StateDirectory = privateTemp(t)
	noneCfg.setupConfig = func(c setupstore.Config) setupstore.Config {
		c = cfg.setupConfig(c)
		c.Policy.StateDirectory = noneCfg.StateDirectory
		return c
	}
	noneApp, err := NewApplication(noneCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer noneApp.Close()
	noneStore := noneApp.Setup.Store
	staged, err := noneStore.StageProvider(noneStore.View().Revision, setupstore.ModeNone, nil)
	if err != nil {
		t.Fatal(err)
	}
	disposable := filepath.Join(wsBase, "disposable")
	if err := os.Mkdir(disposable, 0755); err != nil {
		t.Fatal(err)
	}
	rootPath := zeroConfigVirtualRoot + "/disposable"
	if _, _, err := noneStore.AddRoot(staged.Revision, rootPath, rootPath); err != nil {
		t.Fatal(err)
	}
	noneApp.ActivateWorkspace(t.Context())
	if rt := noneApp.RuntimeStatus(); rt.Mode != setupstore.ModeNone || rt.WorkerOwned || noneStore.View().Setup.Provider.Mode != setupstore.ModeNone {
		t.Fatalf("workspace overrode explicit none: %+v", rt)
	}
	// A replacement directory at the same pathname cannot keep the old run
	// authority on the strength of the stored primary record alone.
	if _, err := noneStore.StageProvider(noneStore.View().Revision, setupstore.ModeBundled, nil); err != nil {
		t.Fatal(err)
	}
	noneApp.ActivateWorkspace(t.Context())
	if rt := noneApp.RuntimeStatus(); !rt.WorkerOwned {
		t.Fatalf("missing worker before directory replacement: %+v", rt)
	}
	if _, err := noneStore.StageProvider(noneStore.View().Revision, setupstore.ModeNone, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(disposable, disposable+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(disposable, 0755); err != nil {
		t.Fatal(err)
	}
	noneApp.ActivateWorkspace(t.Context())
	if rt := noneApp.RuntimeStatus(); rt.Mode != setupstore.ModeNone || noneStore.View().Setup.AppliedProvider.Mode != setupstore.ModeNone {
		t.Fatalf("retained replaced directory: %+v", rt)
	}
	noneApp.Close()

	// 1. Validate & add first workspace root via HTTP API.
	valRec := doJSON(app, http.MethodPost, "/api/v1/setup/root/validate", map[string]any{"path": ws1})
	if valRec.Code != http.StatusOK {
		t.Fatalf("validate root failed: %d %s", valRec.Code, valRec.Body.String())
	}
	var valResp struct {
		CanonicalPath string `json:"canonicalPath"`
		Verdict       string `json:"verdict"`
	}
	if err := json.Unmarshal(valRec.Body.Bytes(), &valResp); err != nil || valResp.Verdict != "ok" {
		t.Fatalf("unexpected validate response: %s", valRec.Body.String())
	}

	getSetupRev := func() uint64 {
		rec := doJSON(app, http.MethodGet, "/api/v1/setup", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/setup failed: %d", rec.Code)
		}
		var s struct {
			Revision uint64 `json:"revision"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		return s.Revision
	}

	addRec := doJSON(app, http.MethodPost, "/api/v1/setup/root/add", map[string]any{
		"ifRevision":           getSetupRev(),
		"path":                 ws1,
		"confirmCanonicalPath": valResp.CanonicalPath,
	})
	if addRec.Code != http.StatusOK {
		t.Fatalf("add root failed: %d %s", addRec.Code, addRec.Body.String())
	}
	var setupAfterAdd struct {
		Revision uint64 `json:"revision"`
		Setup    struct {
			Workspace struct {
				Root struct {
					RootID string `json:"rootId"`
				} `json:"root"`
			} `json:"workspace"`
		} `json:"setup"`
	}
	if err := json.Unmarshal(addRec.Body.Bytes(), &setupAfterAdd); err != nil {
		t.Fatal(err)
	}
	root1ID := setupAfterAdd.Setup.Workspace.Root.RootID
	if root1ID == "" {
		t.Fatalf("missing root1ID: %s", addRec.Body.String())
	}

	// Verify immediate in-process bundled activation.
	rt1 := app.RuntimeStatus()
	if rt1.Mode != "bundled" || !rt1.RegistrationConfirmed || !rt1.WorkerOwned || rt1.ProducerID == nil {
		t.Fatalf("expected active bundled runtime after adding root, got: %+v", rt1)
	}
	producerID := *rt1.ProducerID

	// Verify GET /api/v1/work shows alpha-app with zero warnings, collapsed worktree, and detected run_commands.
	var workResp struct {
		Status    string `json:"status"`
		Directory *struct {
			Coverage struct {
				CollapsedWorktrees int `json:"collapsed_worktrees"`
				MissingDescriptors int `json:"missing_descriptors"`
			} `json:"coverage"`
			Projects []struct {
				ID         string `json:"id"`
				Name       string `json:"name"`
				Purpose    string `json:"purpose"`
				Provenance struct {
					Validation string   `json:"validation"`
					Warnings   []string `json:"warnings"`
					Errors     []string `json:"errors"`
				} `json:"provenance"`
				RunCommands []struct {
					Label   string `json:"label"`
					Command string `json:"command"`
				} `json:"run_commands"`
			} `json:"projects"`
		} `json:"directory"`
		Presentation *struct {
			Projects []struct {
				Folders []struct {
					Path   string `json:"path"`
					Branch string `json:"branch"`
				} `json:"folders"`
			} `json:"projects"`
		} `json:"presentation"`
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		wRec := doJSON(app, http.MethodGet, "/api/v1/work", nil)
		if wRec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/work failed: %d %s", wRec.Code, wRec.Body.String())
		}
		if err := json.Unmarshal(wRec.Body.Bytes(), &workResp); err != nil {
			t.Fatal(err)
		}
		if workResp.Status == "ok" && workResp.Directory != nil && len(workResp.Directory.Projects) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for alpha-app projection: %s", wRec.Body.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	alpha := workResp.Directory.Projects[0]
	if alpha.Name != "Alpha Web App" {
		t.Fatalf("expected derived README H1 name 'Alpha Web App', got %q", alpha.Name)
	}
	if alpha.Provenance.Validation != "valid" || len(alpha.Provenance.Warnings) != 0 || len(alpha.Provenance.Errors) != 0 {
		t.Fatalf("expected zero-config git repo valid with 0 warnings, got %+v", alpha.Provenance)
	}
	if workResp.Directory.Coverage.CollapsedWorktrees != 1 || workResp.Directory.Coverage.MissingDescriptors != 0 {
		t.Fatalf("unexpected coverage: %+v", workResp.Directory.Coverage)
	}
	if workResp.Presentation == nil || len(workResp.Presentation.Projects) != 1 || len(workResp.Presentation.Projects[0].Folders) != 2 {
		t.Fatalf("expected 2 folders (main + linked worktree) in presentation, got %+v", workResp.Presentation)
	}
	if len(alpha.RunCommands) < 3 {
		t.Fatalf("expected package.json + Makefile + ddev run_commands, got %+v", alpha.RunCommands)
	}

	peer.SetSourceContext(*rt1.CatalogueContext)
	var serverEpoch string
	server := func() control.Entry {
		t.Helper()
		rec := doJSON(app, http.MethodGet, controlsPath, nil)
		response := controlsDecoded(t, rec)
		if rec.Code != http.StatusOK || len(response.Enrollments) != 1 {
			t.Fatalf("server controls unavailable: %d %s", rec.Code, rec.Body.String())
		}
		serverEpoch = response.Epoch
		return response.Enrollments[0]
	}
	action := func(kind string, entry control.Entry) {
		t.Helper()
		rec := doJSON(app, http.MethodPost, controlsPath, control.Action{
			Action: kind, ID: entry.ID, Epoch: serverEpoch, Revision: entry.Revision, RunID: entry.RunID,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s failed: %d %s", kind, rec.Code, rec.Body.String())
		}
	}
	stage := func(mode string, directory *string) {
		t.Helper()
		rec := doJSON(app, http.MethodPost, setupProviderStagePath, map[string]any{
			"ifRevision": getSetupRev(), "mode": mode, "catalogueDirectory": directory,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("stage %s failed: %d %s", mode, rec.Code, rec.Body.String())
		}
	}
	action(control.ActionStart, server())
	active := server()
	if active.State != control.StateRunning || active.RunID == "" {
		t.Fatalf("server did not start: %+v", active)
	}
	stage(setupstore.ModeExternal, &ws2)

	// 2. Search for non-Git folder and include it explicitly.
	searchRec := doJSON(app, http.MethodPost, "/api/v1/setup/directory/search", map[string]any{
		"rootId": root1ID,
		"query":  "design",
	})
	if searchRec.Code != http.StatusOK {
		t.Fatalf("search directory failed: %d %s", searchRec.Code, searchRec.Body.String())
	}
	var searchResp struct {
		Entries []struct {
			RelativePath string `json:"relativePath"`
			Explicit     bool   `json:"explicit"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(searchRec.Body.Bytes(), &searchResp); err != nil {
		t.Fatal(err)
	}
	if len(searchResp.Entries) != 1 || searchResp.Entries[0].RelativePath != "design-notes" {
		t.Fatalf("expected design-notes in search results, got %+v", searchResp.Entries)
	}

	addFolderRec := doJSON(app, http.MethodPost, "/api/v1/setup/folders/add", map[string]any{
		"ifRevision":   getSetupRev(),
		"rootId":       root1ID,
		"relativePath": "design-notes",
	})
	if addFolderRec.Code != http.StatusOK {
		t.Fatalf("add explicit folder failed: %d %s", addFolderRec.Code, addFolderRec.Body.String())
	}

	if got := server(); !got.CanStop || got.RunID != active.RunID || app.Setup.Store.View().Setup.Provider.Mode != setupstore.ModeExternal {
		t.Fatalf("folder edit lost the run or the staged external choice: %+v", got)
	}
	stage(setupstore.ModeNone, nil)

	// 3. Add a second workspace root without rotating producer ID.
	valRec2 := doJSON(app, http.MethodPost, "/api/v1/setup/root/validate", map[string]any{"path": ws2})
	if valRec2.Code != http.StatusOK {
		t.Fatalf("validate root2 failed: %d %s", valRec2.Code, valRec2.Body.String())
	}
	var valResp2 struct {
		CanonicalPath string `json:"canonicalPath"`
	}
	if err := json.Unmarshal(valRec2.Body.Bytes(), &valResp2); err != nil {
		t.Fatal(err)
	}
	addRec2 := doJSON(app, http.MethodPost, "/api/v1/setup/root/add", map[string]any{
		"ifRevision":           getSetupRev(),
		"path":                 ws2,
		"confirmCanonicalPath": valResp2.CanonicalPath,
	})
	if addRec2.Code != http.StatusOK {
		t.Fatalf("add root2 failed: %d %s", addRec2.Code, addRec2.Body.String())
	}
	rt2 := app.RuntimeStatus()
	if rt2.ProducerID == nil || *rt2.ProducerID != producerID {
		t.Fatalf("expected producer ID %s preserved after adding extra root, got %+v", producerID, rt2)
	}

	setup := app.Setup.Store.View().Setup
	if setup.Provider.Mode != setupstore.ModeNone || setup.AppliedProvider.Mode != setupstore.ModeBundled {
		t.Fatalf("root edit changed staged or applied provider: %+v", setup)
	}
	got := server()
	if !got.CanStop || got.RunID != active.RunID {
		t.Fatalf("root edit lost Stop: %+v", got)
	}
	action(control.ActionStop, got)
	if stopped := server(); stopped.State != control.StateStopped {
		t.Fatalf("server did not stop: %+v", stopped)
	}

	// Both Work and the applied provider must register all three projects while none is staged.
	deadline = time.Now().Add(5 * time.Second)
	for {
		wRec := doJSON(app, http.MethodGet, "/api/v1/work", nil)
		if wRec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/work failed: %d", wRec.Code)
		}
		if err := json.Unmarshal(wRec.Body.Bytes(), &workResp); err != nil {
			t.Fatal(err)
		}
		bindings := app.Setup.Store.View().Setup.Bindings
		if workResp.Directory != nil && len(workResp.Directory.Projects) == 3 && len(bindings) == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for three projects and bindings: directory=%+v bindings=%+v", workResp.Directory, bindings)
		}
		time.Sleep(50 * time.Millisecond)
	}

	stage(setupstore.ModeBundled, nil)

	// 4. Close and restart in default zero-config mode ("none"): verify bundled discovery resumes automatically.
	app.Close()
	resumed, err := NewApplication(cfg)
	if err != nil {
		t.Fatalf("restart NewApplication failed: %v", err)
	}
	defer resumed.Close()
	if resumed.catalogue == nil {
		t.Fatalf("expected resumed bundled catalogue worker on restart")
	}
	resumed.catalogue.Start(resumed.workerCtx)
	rtResumed := resumed.RuntimeStatus()
	if rtResumed.Mode != "bundled" || !rtResumed.RegistrationConfirmed || !rtResumed.WorkerOwned || rtResumed.ProducerID == nil || *rtResumed.ProducerID != producerID {
		t.Fatalf("expected automatic bundled resumption on restart with producer %s, got %+v", producerID, rtResumed)
	}

	// Removing the primary promotes ws2. Its new identity must never inherit
	// the old authority, including while another provider choice is pending.
	store := resumed.Setup.Store
	postSetup := func(route string, fields map[string]any) {
		t.Helper()
		fields["ifRevision"] = store.View().Revision
		rec := setupAppPost(t, resumed, route, fields)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s failed: %d %s", route, rec.Code, rec.Body.String())
		}
	}
	postSetup(setupProviderStagePath, map[string]any{"mode": setupstore.ModeNone, "catalogueDirectory": nil})
	postSetup(setupRootRemovePath, map[string]any{"rootId": root1ID})
	if rt := resumed.RuntimeStatus(); rt.WorkerOwned || rt.Mode != setupstore.ModeNone || store.View().Setup.AppliedProvider.Mode != setupstore.ModeNone {
		t.Fatalf("retained removed primary: %+v", rt)
	}
	postSetup(setupProviderStagePath, map[string]any{"mode": setupstore.ModeBundled, "catalogueDirectory": nil})
	resumed.ActivateWorkspace(t.Context())
	if rt := resumed.RuntimeStatus(); !rt.WorkerOwned || rt.ProducerID == nil || *rt.ProducerID == producerID {
		t.Fatalf("promoted root lacks its own producer: %+v", rt)
	}

	// 5. Concurrent activation, registration, RuntimeStatus, and Close must never deadlock.
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			resumed.ActivateWorkspace(context.Background())
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			v := resumed.Setup.Store.View()
			_, _ = resumed.Setup.Store.RegisterAllDiscovered(v.Revision)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_ = resumed.RuntimeStatus()
		}
	}()
	go func() {
		defer wg.Done()
		time.Sleep(15 * time.Millisecond)
		resumed.Close()
	}()
	doneCh := make(chan struct{})
	go func() {
		wg.Wait()
		close(doneCh)
	}()
	select {
	case <-doneCh:
	case <-time.After(10 * time.Second):
		t.Fatal("deadlock detected during concurrent ActivateWorkspace / RegisterAllDiscovered / RuntimeStatus / Close")
	}
}

func TestZeroConfigDoesNotOverrideExplicitExternalOrRemovedPrimary(t *testing.T) {
	if !platform.Supported() {
		t.Skip("live zero-config test requires supported platform")
	}
	nativeReader, reason := platform.SystemDirectoryReader()
	if nativeReader == nil {
		t.Skip(reason)
	}

	// Legacy --work-catalogue with empty CatalogueMode resolves to ModeExternal
	// and must NEVER wire OnWorkspaceChanged or dynamic activation.
	stateDir := privateTemp(t)
	extDir := filepath.Join(filepath.Dir(stateDir), "external-cat")
	if err := os.MkdirAll(extDir, 0700); err != nil {
		t.Fatal(err)
	}
	extApp, err := NewApplication(ApplicationConfig{
		StateDirectory: stateDir,
		Work:           &work.Config{Directory: extDir},
		Assets:         fstest.MapFS{"index.html": {Data: []byte("ok")}},
		History:        "off",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer extApp.Close()
	if extApp.dynamicAllowed || extApp.Setup.OnWorkspaceChanged != nil {
		t.Fatalf("legacy external mode must not enable dynamic workspace activation")
	}
}

// setupAppPost sends one authenticated same-origin setup request to the
// application's own handler.
func setupAppPost(t *testing.T, a *Application, route string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := os.ReadFile(a.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", a.URL+route, strings.NewReader(mustJSON(body)))
	r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(raw)))
	r.Header.Set("Origin", a.URL)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.server.Handler.ServeHTTP(w, r)
	return w
}
