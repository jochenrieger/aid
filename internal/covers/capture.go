package covers

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"image/png"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// The reasons a capture ends without a picture. They are the API's codes and
// the only thing kept or shown about a failure.
var (
	ErrNoBrowser  = errors.New("browser-missing")
	ErrBrowser    = errors.New("browser-failed")
	ErrNotLocal   = errors.New("address-not-local")
	ErrPageFailed = errors.New("page-failed")
	ErrPageError  = errors.New("page-error-status")
	ErrRedirected = errors.New("page-left-project")
	ErrSignIn     = errors.New("page-needs-sign-in")
	ErrBlank      = errors.New("page-blank")
	ErrTooLarge   = errors.New("image-too-large")
	ErrTimeout    = errors.New("capture-timeout")
)

const (
	viewWidth  = 1280
	viewHeight = 800
	// captureLimit bounds one capture with the browser's start and end.
	captureLimit = 60 * time.Second
	// navigateLimit covers a development server that compiles on first use.
	navigateLimit = 30 * time.Second
	// settleLimit ends the wait for a page that never becomes quiet.
	settleLimit = 8 * time.Second
	fontsLimit  = 3 * time.Second
	paintDelay  = 600 * time.Millisecond
	hideDelay   = 300 * time.Millisecond
	blankDelay  = 3 * time.Second
	// blankColours is the number of distinct coarse colours below which a
	// page counts as not painted. The plainest real page of the trial had 51.
	blankColours = 4
)

//go:embed hide.js
var hideScript string

// LocalAddress reports whether raw is a plain http or https address of this
// Mac: a loopback name or address, or a DDEV project name.
func LocalAddress(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.User == nil && parsed.Opaque == "" && localHost(parsed.Hostname())
}

func localHost(host string) bool {
	host = strings.ToLower(host)
	return host == "127.0.0.1" || host == "::1" || host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".ddev.site")
}

// browserArguments start a browser that can reach this Mac only. Two
// independent rules enforce it: every other name and address fails to
// resolve, and what is not local goes to a proxy address where nothing
// listens. DDEV names are answered here, so no DNS request leaves either.
func browserArguments(profile string) []string {
	return []string{
		"--headless", "--remote-debugging-pipe", "--user-data-dir=" + profile,
		"--host-resolver-rules=MAP *.ddev.site 127.0.0.1, MAP * ~NOTFOUND, EXCLUDE localhost, EXCLUDE *.localhost, EXCLUDE 127.0.0.1, EXCLUDE ::1, EXCLUDE [::1]",
		"--proxy-server=http://127.0.0.1:9", "--proxy-bypass-list=<-loopback>;127.0.0.1;[::1];localhost;*.localhost;*.ddev.site",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp", "--disable-quic",
		"--no-first-run", "--no-default-browser-check", "--disable-background-networking", "--disable-component-update", "--disable-default-apps",
		"--disable-domain-reliability", "--disable-sync", "--disable-extensions", "--disable-breakpad", "--metrics-recording-only", "--no-pings",
		"--disable-features=Translate,OptimizationHints,MediaRouter,DialMediaRouteProvider",
		"--use-mock-keychain", "--password-store=basic", "--mute-audio", "--hide-scrollbars", "about:blank",
	}
}

// Browser takes pictures with an installed browser. Profile is a directory
// AID owns that is emptied before and after every capture.
type Browser struct {
	Path    string
	Profile string
	// without drops one argument by its prefix; a test proves each network
	// rule alone with it.
	without string
}

// Capture opens address in a new headless browser and returns a WebP picture
// of its first screen. The browser and its profile are gone when it returns.
func (b Browser) Capture(ctx context.Context, address string) ([]byte, error) {
	if !LocalAddress(address) {
		return nil, ErrNotLocal
	}
	if b.Path == "" {
		return nil, ErrNoBrowser
	}
	ctx, cancel := context.WithTimeout(ctx, captureLimit)
	defer cancel()
	data, err := b.run(ctx, address)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, ErrTimeout
	}
	return data, err
}

func (b Browser) run(ctx context.Context, address string) ([]byte, error) {
	if os.RemoveAll(b.Profile) != nil || os.Mkdir(b.Profile, 0o700) != nil {
		return nil, ErrBrowser
	}
	defer removeProfile(b.Profile)
	commandsIn, commandsOut, err := os.Pipe()
	if err != nil {
		return nil, ErrBrowser
	}
	defer commandsOut.Close()
	answersIn, answersOut, err := os.Pipe()
	if err != nil {
		commandsIn.Close()
		return nil, ErrBrowser
	}
	defer answersIn.Close()
	arguments := slices.DeleteFunc(browserArguments(b.Profile), func(argument string) bool { return b.without != "" && strings.HasPrefix(argument, b.without) })
	cmd := exec.Command(b.Path, arguments...)
	// Chrome reads commands from descriptor 3 and answers on 4.
	cmd.ExtraFiles = []*os.File{commandsIn, answersOut}
	cmd.Env = browserEnvironment(os.Getenv)
	ownGroup(cmd)
	err = cmd.Start()
	commandsIn.Close()
	answersOut.Close()
	if err != nil {
		return nil, ErrBrowser
	}
	client := newDevtools(answersIn, commandsOut)
	defer func() {
		closing, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		client.call(closing, "", "Browser.close", nil, nil)
		select {
		case <-client.done:
		case <-closing.Done():
		}
		cancel()
		// The group holds only this browser and its helpers. The browser is
		// not reaped yet, so its number cannot belong to another process.
		endGroup(cmd)
		cmd.Wait()
	}()
	return picture(ctx, client, address)
}

// removeProfile tries again for a moment: a helper of the ended browser can
// still write a last file.
func removeProfile(directory string) {
	for range 20 {
		if os.RemoveAll(directory) == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func browserEnvironment(get func(string) string) []string {
	environment := []string{"LANG=C.UTF-8", "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	for _, name := range []string{"HOME", "USER", "LOGNAME", "TMPDIR"} {
		if value := get(name); value != "" {
			environment = append(environment, name+"="+value)
		}
	}
	return environment
}

type object = map[string]any

// watch follows the events of the one page: the status of its last document,
// its current load and whether that load has become quiet. It dismisses the
// page's own dialogs, which would block every later command.
type watch struct {
	client  *devtools
	session string
	frame   string
	loader  string
	status  int
	quiet   map[string]bool
}

func (w *watch) take(ctx context.Context, event devtoolsEvent) {
	if event.Session != w.session {
		return
	}
	switch event.Method {
	case "Page.javascriptDialogOpening":
		w.client.call(ctx, w.session, "Page.handleJavaScriptDialog", object{"accept": false}, nil)
	case "Page.lifecycleEvent":
		var p struct{ FrameID, LoaderID, Name string }
		if json.Unmarshal(event.Params, &p) == nil && p.FrameID == w.frame && p.Name == "networkAlmostIdle" {
			w.quiet[p.LoaderID] = true
		}
	case "Page.frameNavigated":
		var p struct {
			Frame struct{ ID, LoaderID string }
		}
		if json.Unmarshal(event.Params, &p) == nil && p.Frame.ID == w.frame {
			w.loader = p.Frame.LoaderID
		}
	case "Network.responseReceived":
		var p struct {
			FrameID, Type string
			Response      struct{ Status int }
		}
		if json.Unmarshal(event.Params, &p) == nil && p.FrameID == w.frame && p.Type == "Document" {
			w.status = p.Response.Status
		}
	}
}

// wait takes events for at most limit, or until done reports true.
func (w *watch) wait(ctx context.Context, limit time.Duration, done func() bool) error {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for !done() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		case event, open := <-w.client.events:
			if !open {
				return ErrBrowser
			}
			w.take(ctx, event)
		}
	}
	return nil
}

// evaluate runs one fixed expression. A page that does not answer within
// limit leaves out as it was.
func (w *watch) evaluate(ctx context.Context, limit time.Duration, expression string, out any) {
	bounded, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var answer struct {
		Result struct{ Value json.RawMessage }
	}
	if w.client.call(bounded, w.session, "Runtime.evaluate", object{"expression": expression, "awaitPromise": true, "returnByValue": true}, &answer) == nil && out != nil {
		json.Unmarshal(answer.Result.Value, out)
	}
}

func (w *watch) screenshot(ctx context.Context, params object) ([]byte, error) {
	var answer struct{ Data []byte }
	if err := w.client.call(ctx, w.session, "Page.captureScreenshot", params, &answer); err != nil {
		return nil, err
	}
	return answer.Data, nil
}

func picture(ctx context.Context, client *devtools, address string) ([]byte, error) {
	never := func() bool { return false }
	var target struct{ TargetID string }
	var attached struct{ SessionID string }
	if client.call(ctx, "", "Browser.setDownloadBehavior", object{"behavior": "deny"}, nil) != nil ||
		client.call(ctx, "", "Target.createTarget", object{"url": "about:blank"}, &target) != nil ||
		client.call(ctx, "", "Target.attachToTarget", object{"targetId": target.TargetID, "flatten": true}, &attached) != nil {
		return nil, ErrBrowser
	}
	w := &watch{client: client, session: attached.SessionID, frame: target.TargetID, quiet: map[string]bool{}}
	for _, step := range []struct {
		method string
		params object
	}{
		{"Page.enable", nil}, {"Network.enable", nil},
		{"Page.setLifecycleEventsEnabled", object{"enabled": true}},
		{"Emulation.setDeviceMetricsOverride", object{"width": viewWidth, "height": viewHeight, "deviceScaleFactor": 1, "mobile": false}},
		{"Emulation.setEmulatedMedia", object{"features": []object{{"name": "prefers-reduced-motion", "value": "reduce"}}}},
	} {
		if client.call(ctx, w.session, step.method, step.params, nil) != nil {
			return nil, ErrBrowser
		}
	}
	navigating, cancel := context.WithTimeout(ctx, navigateLimit)
	var navigated struct{ LoaderID, ErrorText string }
	err := client.call(navigating, w.session, "Page.navigate", object{"url": address}, &navigated)
	cancel()
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, ErrTimeout
	}
	if err != nil || navigated.ErrorText != "" {
		return nil, ErrPageFailed
	}
	w.loader = navigated.LoaderID
	if err := w.wait(ctx, settleLimit, func() bool { return w.quiet[w.loader] }); err != nil {
		return nil, err
	}
	w.evaluate(ctx, fontsLimit, "document.fonts.ready.then(() => true)", nil)
	if err := w.wait(ctx, paintDelay, never); err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		var place string
		var password bool
		w.evaluate(ctx, fontsLimit, "location.href", &place)
		if err := accepted(address, place, w.status); err != nil {
			return nil, err
		}
		w.evaluate(ctx, fontsLimit, "!!document.querySelector('input[type=password]')", &password)
		if password {
			return nil, ErrSignIn
		}
		w.evaluate(ctx, fontsLimit, hideScript, nil)
		if err := w.wait(ctx, hideDelay, never); err != nil {
			return nil, err
		}
		small, err := w.screenshot(ctx, object{"format": "png", "clip": object{"x": 0, "y": 0, "width": viewWidth, "height": viewHeight, "scale": 0.05}})
		if err != nil {
			return nil, ErrBrowser
		}
		if !blank(small) {
			break
		}
		if attempt > 0 {
			return nil, ErrBlank
		}
		if err := w.wait(ctx, blankDelay, never); err != nil {
			return nil, err
		}
	}
	for _, quality := range []int{80, 50} {
		data, err := w.screenshot(ctx, object{"format": "webp", "quality": quality})
		if err != nil || !validImage(data, ".webp") {
			return nil, ErrBrowser
		}
		if len(data) <= ImageLimit {
			return data, nil
		}
	}
	return nil, ErrTooLarge
}

// accepted judges where the page ended up and what its server answered. A
// status of zero is a page no request was made for, such as one from a
// service worker, and is judged by its picture alone.
func accepted(asked, place string, status int) error {
	from, err := url.Parse(asked)
	if err != nil {
		return ErrPageFailed
	}
	to, err := url.Parse(place)
	if err != nil || place == "" || to.Scheme == "chrome-error" {
		return ErrPageFailed
	}
	if status >= 400 {
		return ErrPageError
	}
	loopback := func(host string) bool { return host == "127.0.0.1" || host == "::1" || host == "localhost" }
	if !strings.EqualFold(from.Host, to.Host) && !(loopback(from.Hostname()) && loopback(to.Hostname()) && from.Port() == to.Port()) &&
		!(from.Hostname() == to.Hostname() && from.Port() == "" && to.Port() == "") {
		return ErrRedirected
	}
	return nil
}

func blank(small []byte) bool {
	picture, err := png.Decode(bytes.NewReader(small))
	if err != nil {
		return true
	}
	colours, area := map[[3]uint32]bool{}, picture.Bounds()
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			r, g, b, _ := picture.At(x, y).RGBA()
			colours[[3]uint32{r >> 12, g >> 12, b >> 12}] = true
			if len(colours) >= blankColours {
				return false
			}
		}
	}
	return true
}
