package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/catalogueworker"
	"github.com/jochenrieger/aid/internal/prerequisites"
	"github.com/jochenrieger/aid/internal/production"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/state"
)

func workspaceCommand(ctx context.Context, args []string, env environment, out, errout io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errout, workspaceUsage)
		return exitUsage
	}
	if len(args) == 1 && isHelpFlag(args[0]) {
		fmt.Fprintln(out, workspaceUsage)
		return exitDone
	}
	sub := args[0]
	switch sub {
	case "add", "list", "remove":
	default:
		fmt.Fprintln(errout, workspaceUsage)
		return exitUsage
	}

	flags := flag.NewFlagSet("aid workspace "+sub, flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), workspaceUsage)
		flags.PrintDefaults()
	}
	port := flags.Int("port", 0, "loopback port of the running dashboard (default: installed port or 3140)")
	var stateDir singleStringFlag
	flags.Var(&stateDir, "state-dir", "private state directory containing auth.token and setup.json")
	flags.SetOutput(errout)

	// Allow flags either before or after the positional directory argument so
	// both `aid workspace add ~/projects --port 3149` and `aid workspace add --port 3149 ~/projects` work.
	reordered := reorderFlagsFirst(args[1:])
	if err := flags.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(out)
			flags.Usage()
			return exitDone
		}
		fmt.Fprintln(errout, workspaceUsage)
		return exitUsage
	}
	if *port < 0 || *port > 65535 {
		fmt.Fprintln(errout, "--port must be between 1 and 65535")
		return exitUsage
	}
	resolvedState, err := resolveWorkspaceStateDir(stateDir)
	if err != nil {
		fmt.Fprintln(errout, "aid workspace:", prerequisites.HumanText(err.Error()))
		return exitUsage
	}
	targetPort := *port
	if targetPort == 0 {
		targetPort = installedDashboardPort(env.host)
	}

	pos := flags.Args()
	switch sub {
	case "list":
		if len(pos) != 0 {
			fmt.Fprintln(errout, workspaceUsage)
			return exitUsage
		}
		if err := workspaceList(ctx, targetPort, resolvedState, out); err != nil {
			fmt.Fprintln(errout, "aid workspace list:", prerequisites.HumanText(err.Error()))
			return exitFailed
		}
		return exitDone
	case "add":
		if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
			fmt.Fprintln(errout, workspaceUsage)
			return exitUsage
		}
		targetPath, err := canonicalWorkspaceArg(pos[0])
		if err != nil {
			fmt.Fprintln(errout, "aid workspace add:", prerequisites.HumanText(err.Error()))
			return exitFailed
		}
		if err := workspaceAdd(ctx, targetPort, resolvedState, targetPath, out); err != nil {
			fmt.Fprintln(errout, "aid workspace add:", prerequisites.HumanText(err.Error()))
			return exitFailed
		}
		return exitDone
	case "remove":
		if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
			fmt.Fprintln(errout, workspaceUsage)
			return exitUsage
		}
		if err := workspaceRemove(ctx, targetPort, resolvedState, strings.TrimSpace(pos[0]), out); err != nil {
			fmt.Fprintln(errout, "aid workspace remove:", prerequisites.HumanText(err.Error()))
			return exitFailed
		}
		return exitDone
	}
	return exitUsage
}

func reorderFlagsFirst(args []string) []string {
	var flagArgs, posArgs []string
	seenEnd := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			seenEnd = true
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flagArgs = append(flagArgs, a)
			if !strings.Contains(a, "=") && (a == "--port" || a == "-port" || a == "--state-dir" || a == "-state-dir") && i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
			continue
		}
		posArgs = append(posArgs, a)
	}
	if seenEnd {
		flagArgs = append(flagArgs, "--")
	}
	return append(flagArgs, posArgs...)
}

func resolveWorkspaceStateDir(flagVal singleStringFlag) (string, error) {
	if flagVal.set {
		normalized, ok := production.NormalizeDirectoryPath(flagVal.value)
		if !ok || normalized == "/" {
			return "", errors.New("--state-dir must be a clean absolute directory path")
		}
		return normalized, nil
	}
	if host, err := production.NewSystem(); err == nil {
		return host.Paths.State, nil
	}
	return state.DefaultDirectory()
}

func canonicalWorkspaceArg(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("workspace folder path is required")
	}
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		return raw, nil
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", errors.New("could not resolve workspace path")
	}
	return filepath.Clean(abs), nil
}

// verifiedDashboardSession authenticates with a running AID dashboard using
// mutual HMAC bootstrap -> ephemeral session cookie + X-AID-Session claim.
// The permanent token is never transmitted over TCP.
type verifiedDashboardSession struct {
	origin     string
	client     *http.Client
	transport  *http.Transport
	cookie     string
	sessionKey string
}

func openVerifiedDashboardSession(ctx context.Context, port int, stateDir string) (*verifiedDashboardSession, error) {
	token, err := state.ReadOperatorToken(stateDir)
	if err != nil {
		return nil, err
	}
	// Pin the entire session lifecycle to the single TCP connection mutually
	// authenticated by HMAC-SHA256 during requestBootstrapURL. Any reconnect
	// is refused so a process taking over the port cannot intercept subsequent
	// exchanges or API calls.
	var dialCount atomic.Int32
	baseDialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:               nil,
		DisableKeepAlives:   false,
		MaxIdleConns:        1,
		MaxIdleConnsPerHost: 1,
		MaxConnsPerHost:     1,
		DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
			if dialCount.Add(1) > 1 {
				return nil, errors.New("dashboard connection closed; refusing unverified reconnect")
			}
			return baseDialer.DialContext(dctx, network, addr)
		},
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	bootstrapURL, err := requestBootstrapURL(ctx, port, token, client)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, err
	}
	origin := fmt.Sprintf("http://127.0.0.1:%d", port)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, bootstrapURL, nil)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		transport.CloseIdleConnections()
		return nil, fmt.Errorf("dashboard refused session exchange (HTTP %d)", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "/#aid-claim=") {
		transport.CloseIdleConnections()
		return nil, errors.New("dashboard returned an invalid session claim")
	}
	claimKey := strings.TrimPrefix(loc, "/#aid-claim=")
	decodedClaim, err := base64.RawURLEncoding.Strict().DecodeString(claimKey)
	if err != nil || len(decodedClaim) != 32 {
		transport.CloseIdleConnections()
		return nil, errors.New("dashboard returned an invalid session claim")
	}
	wantCookieName := fmt.Sprintf("aid_session_%d", port)
	var cookiePair string
	matchingCookies := 0
	for _, c := range resp.Cookies() {
		if c.Name == wantCookieName {
			matchingCookies++
			if c.Value != "" {
				cookiePair = c.Name + "=" + c.Value
			}
		}
	}
	if matchingCookies != 1 || cookiePair == "" {
		transport.CloseIdleConnections()
		return nil, errors.New("dashboard did not issue a unique session cookie")
	}
	claimBody, _ := json.Marshal(map[string]string{"claim": claimKey})
	claimReq, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/v1/auth/claim", bytes.NewReader(claimBody))
	if err != nil {
		transport.CloseIdleConnections()
		return nil, err
	}
	claimReq.Header.Set("Origin", origin)
	claimReq.Header.Set("Content-Type", "application/json")
	claimReq.Header.Set("Cookie", cookiePair)
	claimResp, err := client.Do(claimReq)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, err
	}
	claimRaw, _ := io.ReadAll(io.LimitReader(claimResp.Body, 4096))
	claimResp.Body.Close()
	if claimResp.StatusCode != http.StatusOK {
		transport.CloseIdleConnections()
		return nil, fmt.Errorf("dashboard refused session claim (HTTP %d)", claimResp.StatusCode)
	}
	var claimed struct {
		SessionKey string `json:"sessionKey"`
	}
	if json.Unmarshal(claimRaw, &claimed) != nil || claimed.SessionKey == "" {
		transport.CloseIdleConnections()
		return nil, errors.New("dashboard returned an invalid session key")
	}
	return &verifiedDashboardSession{origin: origin, client: client, transport: transport, cookie: cookiePair, sessionKey: claimed.SessionKey}, nil
}

func (s *verifiedDashboardSession) close() {
	if s == nil {
		return
	}
	// Use an independent bounded context so logout still revokes the session
	// cleanly even if the caller's command context was canceled.
	logoutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(logoutCtx, http.MethodPost, s.origin+"/api/v1/auth/logout", bytes.NewReader([]byte("{}")))
	if err == nil {
		req.Header.Set("Origin", s.origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Cookie", s.cookie)
		req.Header.Set("X-AID-Session", s.sessionKey)
		if resp, err := s.client.Do(req); err == nil {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
			resp.Body.Close()
		}
	}
	s.transport.CloseIdleConnections()
}

func (s *verifiedDashboardSession) get(ctx context.Context, path string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.origin+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Cookie", s.cookie)
	req.Header.Set("X-AID-Session", s.sessionKey)
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, data, err
}

func (s *verifiedDashboardSession) post(ctx context.Context, path string, payload any) (int, []byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.origin+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Origin", s.origin)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", s.cookie)
	req.Header.Set("X-AID-Session", s.sessionKey)
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, data, err
}

type apiSetupEnvelope struct {
	Available bool   `json:"available"`
	Revision  uint64 `json:"revision"`
	Setup     *struct {
		Workspace struct {
			Root  *struct{ RootID, Path, Identity string }  `json:"root"`
			Roots []struct{ RootID, Path, Identity string } `json:"roots"`
		} `json:"workspace"`
		Provider struct {
			Applied struct {
				Mode string `json:"mode"`
			} `json:"applied"`
			State string `json:"state"`
		} `json:"provider"`
		Bindings []struct{ BindingID, Path, State string } `json:"bindings"`
	} `json:"setup"`
	Error  string `json:"error"`
	Reason string `json:"reason"`
}

func formatAPIError(data []byte, status int) error {
	var e struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(data, &e) == nil && e.Error != "" {
		if e.Reason != "" {
			return fmt.Errorf("%s (%s)", e.Error, e.Reason)
		}
		return errors.New(e.Error)
	}
	return fmt.Errorf("dashboard returned HTTP %d", status)
}

func workspaceList(ctx context.Context, port int, stateDir string, out io.Writer) error {
	if sess, err := openVerifiedDashboardSession(ctx, port, stateDir); err == nil {
		defer sess.close()
		code, data, reqErr := sess.get(ctx, "/api/v1/setup")
		if reqErr == nil && code == http.StatusOK {
			var env apiSetupEnvelope
			if json.Unmarshal(data, &env) == nil && env.Available && env.Setup != nil {
				roots := env.Setup.Workspace.Roots
				if len(roots) == 0 && env.Setup.Workspace.Root != nil {
					roots = append(roots, *env.Setup.Workspace.Root)
				}
				if len(roots) == 0 {
					fmt.Fprintln(out, "No workspace folders registered. Add one with: aid workspace add <dir>")
					return nil
				}
				for _, r := range roots {
					fmt.Fprintf(out, "%s\t%s\t(%s)\n", prerequisites.HumanText(r.RootID), prerequisites.HumanText(r.Path), prerequisites.HumanText(r.Identity))
				}
				return nil
			}
		}
	}
	// Offline read-only snapshot.
	hostID, err := state.ReadOperatorHostID(stateDir)
	if err != nil {
		fmt.Fprintln(out, "No workspace folders registered. Add one with: aid workspace add <dir>")
		return nil
	}
	view, err := setupstore.ReadSnapshot(stateDir, hostID)
	if err != nil || !view.Available || view.Setup == nil {
		fmt.Fprintln(out, "No workspace folders registered. Add one with: aid workspace add <dir>")
		return nil
	}
	roots := view.Setup.Workspace.AllRoots()
	if len(roots) == 0 {
		fmt.Fprintln(out, "No workspace folders registered. Add one with: aid workspace add <dir>")
		return nil
	}
	for _, r := range roots {
		fmt.Fprintf(out, "%s\t%s\n", prerequisites.HumanText(r.RootID), prerequisites.HumanText(r.Path))
	}
	return nil
}

func prepareOfflineBundled(ctx context.Context, store *setupstore.Store, hostID, stateDir string, view setupstore.View) {
	if view.Setup == nil || view.Setup.Workspace.Root == nil {
		return
	}
	if view.Setup.Provider == nil ||
		(view.Setup.Provider.Mode == setupstore.ModeBundled && (view.Setup.Provider.RootID == nil || *view.Setup.Provider.RootID != view.Setup.Workspace.Root.RootID)) {
		staged, stageErr := store.StageProvider(view.Revision, setupstore.ModeBundled, nil)
		if stageErr != nil || staged.Setup == nil || staged.Setup.Provider == nil {
			return
		}
		view = staged
	}
	if view.Setup.Provider == nil || view.Setup.Provider.Mode != setupstore.ModeBundled || view.Setup.Provider.ProducerID == nil {
		return
	}
	deps := catalogueprovider.FilesystemDependencies{
		CheckBundled: func(c context.Context, r catalogueprovider.Registration) error {
			return catalogueworker.InspectPrepared(c, catalogueworker.Config{
				HostID: r.HostID, ProducerID: r.ProducerID, RootID: *r.RootID,
				WorkspaceRoot: *r.WorkspaceRoot, StateDirectory: r.StateDirectory,
				CatalogueDirectory: r.CatalogueDirectory, RootEvidence: *r.RootEvidence,
				CatalogueEvidence: r.CatalogueEvidence,
			}, catalogueworker.Dependencies{})
		},
	}
	if sel, _, prepErr := catalogueprovider.Prepare(ctx, catalogueprovider.Expectations{
		HostID:         hostID,
		StateDirectory: stateDir,
		ProducerID:     *view.Setup.Provider.ProducerID,
	}, *view.Setup.Provider, view.Setup.Workspace.Root, deps); prepErr == nil {
		reg := sel.Registration()
		store.SetRunning(setupstore.Running{
			Mode:               setupstore.ModeBundled,
			ProducerID:         reg.ProducerID,
			CatalogueDirectory: reg.CatalogueDirectory,
			WorkspaceRoot:      *reg.WorkspaceRoot,
		})
		_ = store.ConfirmFrozen(sel.Applied(time.Now()))
		sel.Close()
	}
}

func workspaceAdd(ctx context.Context, port int, stateDir, dirPath string, out io.Writer) error {
	if sess, err := openVerifiedDashboardSession(ctx, port, stateDir); err == nil {
		defer sess.close()
		code, valData, reqErr := sess.post(ctx, "/api/v1/setup/root/validate", map[string]any{"path": dirPath})
		if reqErr != nil {
			return reqErr
		}
		if code != http.StatusOK {
			return formatAPIError(valData, code)
		}
		var verdict struct {
			CanonicalPath *string `json:"canonicalPath"`
			Verdict       string  `json:"verdict"`
			Reason        *string `json:"reason"`
		}
		if json.Unmarshal(valData, &verdict) != nil || verdict.Verdict != "ok" || verdict.CanonicalPath == nil {
			if verdict.Reason != nil && *verdict.Reason != "" {
				return fmt.Errorf("folder refused (%s)", *verdict.Reason)
			}
			return errors.New("folder could not be validated")
		}
		code, setupData, reqErr := sess.get(ctx, "/api/v1/setup")
		if reqErr != nil {
			return reqErr
		}
		if code != http.StatusOK {
			return formatAPIError(setupData, code)
		}
		var current apiSetupEnvelope
		if json.Unmarshal(setupData, &current) != nil || !current.Available {
			return errors.New("setup store is unavailable")
		}
		code, addData, reqErr := sess.post(ctx, "/api/v1/setup/root/add", map[string]any{
			"ifRevision":           current.Revision,
			"path":                 dirPath,
			"confirmCanonicalPath": *verdict.CanonicalPath,
		})
		if reqErr != nil {
			return reqErr
		}
		if code != http.StatusOK {
			return formatAPIError(addData, code)
		}
		var updated apiSetupEnvelope
		_ = json.Unmarshal(addData, &updated)
		safePath := prerequisites.HumanText(*verdict.CanonicalPath)
		resolvedCount := 0
		providerMode := "unknown"
		providerState := "unknown"
		if updated.Setup != nil {
			for _, b := range updated.Setup.Bindings {
				if b.State == "resolved" {
					resolvedCount++
				}
			}
			if updated.Setup.Provider.Applied.Mode != "" {
				providerMode = updated.Setup.Provider.Applied.Mode
			}
			if updated.Setup.Provider.State != "" {
				providerState = updated.Setup.Provider.State
			}
		}
		if providerMode == setupstore.ModeBundled && providerState == "in-sync" {
			fmt.Fprintf(out, "Added workspace folder %s (provider: %s/%s; %d resolved project(s) active in AID).\n", safePath, prerequisites.HumanText(providerMode), prerequisites.HumanText(providerState), resolvedCount)
		} else {
			fmt.Fprintf(out, "Saved workspace folder %s (provider: %s/%s).\n", safePath, prerequisites.HumanText(providerMode), prerequisites.HumanText(providerState))
		}
		return nil
	}

	// Dashboard is not running: update setup.json cleanly under the state instance lock.
	private, err := state.Open(stateDir, "")
	if err != nil {
		return errors.New("could not open AID state directory (is the dashboard running on another port?)")
	}
	defer private.Close()
	policy := setupstore.Policy{TempDirectory: filepath.Clean(os.TempDir())}
	if abs, err := filepath.Abs(stateDir); err == nil {
		policy.StateDirectory = abs
	}
	if home, err := setupstore.SystemPlatform().Home(); err == nil {
		policy.RuntimeDirectory = filepath.Join(home, "Library", "Application Support", "ai-dashboard-runtime")
	}
	store := setupstore.OpenFile(stateDir, setupstore.Config{
		HostID:   private.HostID,
		Platform: setupstore.SystemPlatform(),
		Policy:   policy,
		Running:  setupstore.Running{Mode: setupstore.ModeNone},
	})
	defer store.Close()
	canonical, refusal := store.ValidateRoot(dirPath)
	if refusal != "" || canonical == nil {
		return fmt.Errorf("folder refused (%s)", refusal)
	}
	view := store.View()
	if !view.Available || !view.Writable {
		return errors.New("setup store is unavailable")
	}
	view, added, err := store.AddRoot(view.Revision, dirPath, *canonical)
	if err != nil {
		return err
	}
	prepareOfflineBundled(ctx, store, private.HostID, stateDir, view)
	fmt.Fprintf(out, "Added workspace folder %s (%s). Start or open AID to view discovered projects.\n", prerequisites.HumanText(added.Path), prerequisites.HumanText(added.RootID))
	return nil
}

func workspaceRemove(ctx context.Context, port int, stateDir, target string, out io.Writer) error {
	matchRoot := func(roots []struct{ RootID, Path, Identity string }, query string) (string, string, bool) {
		for _, r := range roots {
			if r.RootID == query || r.Path == query {
				return r.RootID, r.Path, true
			}
		}
		if abs, err := canonicalWorkspaceArg(query); err == nil {
			for _, r := range roots {
				if r.Path == abs {
					return r.RootID, r.Path, true
				}
			}
		}
		return "", "", false
	}

	if sess, err := openVerifiedDashboardSession(ctx, port, stateDir); err == nil {
		defer sess.close()
		code, setupData, reqErr := sess.get(ctx, "/api/v1/setup")
		if reqErr != nil {
			return reqErr
		}
		if code != http.StatusOK {
			return formatAPIError(setupData, code)
		}
		var current apiSetupEnvelope
		if json.Unmarshal(setupData, &current) != nil || !current.Available || current.Setup == nil {
			return errors.New("setup store is unavailable")
		}
		roots := current.Setup.Workspace.Roots
		if len(roots) == 0 && current.Setup.Workspace.Root != nil {
			roots = append(roots, *current.Setup.Workspace.Root)
		}
		rootID, rootPath, ok := matchRoot(roots, target)
		if !ok {
			return errors.New("workspace folder is not registered")
		}
		code, rmData, reqErr := sess.post(ctx, "/api/v1/setup/root/remove", map[string]any{
			"ifRevision": current.Revision,
			"rootId":     rootID,
		})
		if reqErr != nil {
			return reqErr
		}
		if code != http.StatusOK {
			return formatAPIError(rmData, code)
		}
		fmt.Fprintf(out, "Removed workspace folder %s (%s).\n", prerequisites.HumanText(rootPath), prerequisites.HumanText(rootID))
		return nil
	}

	private, err := state.Open(stateDir, "")
	if err != nil {
		return errors.New("could not open AID state directory (is the dashboard running on another port?)")
	}
	defer private.Close()
	store := setupstore.OpenFile(stateDir, setupstore.Config{
		HostID:   private.HostID,
		Platform: setupstore.SystemPlatform(),
		Running:  setupstore.Running{Mode: setupstore.ModeNone},
	})
	defer store.Close()
	view := store.View()
	if !view.Available || !view.Writable || view.Setup == nil {
		return errors.New("setup store is unavailable")
	}
	var rootID, rootPath string
	absTarget, _ := canonicalWorkspaceArg(target)
	for _, r := range view.Setup.Workspace.AllRoots() {
		if r.RootID == target || r.Path == target || (absTarget != "" && r.Path == absTarget) {
			rootID, rootPath = r.RootID, r.Path
			break
		}
	}
	if rootID == "" {
		return errors.New("workspace folder is not registered")
	}
	after, err := store.RemoveRoot(view.Revision, rootID)
	if err != nil {
		return err
	}
	if after.Setup != nil && after.Setup.Workspace.Root != nil && after.Setup.Provider != nil && after.Setup.Provider.Mode == setupstore.ModeBundled {
		prepareOfflineBundled(ctx, store, private.HostID, stateDir, after)
	}
	fmt.Fprintf(out, "Removed workspace folder %s (%s).\n", prerequisites.HumanText(rootPath), prerequisites.HumanText(rootID))
	return nil
}
