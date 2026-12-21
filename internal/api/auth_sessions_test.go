package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jochenrieger/aid/internal/state"
)

const sessionAuthority = "127.0.0.1:8123"

// memorySessions is an in-memory browser-sessions.json.
type memorySessions struct {
	data     []byte
	loadErr  error
	writeErr error
	writes   int
}

func (f *memorySessions) Load() ([]byte, bool, error) { return f.data, f.data != nil, f.loadErr }
func (f *memorySessions) Replace(content []byte) error {
	if f.writeErr != nil && !errors.Is(f.writeErr, state.ErrNamesUncertain) {
		return f.writeErr
	}
	f.writes++
	f.data = append([]byte(nil), content...)
	return f.writeErr
}

// sessionWorld is one state directory across restarts, on a movable clock.
type sessionWorld struct {
	t         *testing.T
	now       time.Time
	file      *memorySessions
	token     string
	authority string
	h         *Handler
}

func newSessionWorld(t *testing.T) *sessionWorld {
	w := &sessionWorld{t: t, now: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC), file: &memorySessions{}, token: syntheticToken, authority: sessionAuthority}
	w.kill()
	return w
}

// kill starts a new process without letting the old one save anything.
func (w *sessionWorld) kill() {
	w.t.Helper()
	w.h, _ = newHandler(w.t)
	w.h.config.Authority = w.authority
	w.h.auth = newPersistentAuthStore(func() time.Time { return w.now }, w.file, w.token, w.authority)
}

func (w *sessionWorld) restart() {
	w.t.Helper()
	w.h.auth.close()
	w.kill()
}

func (w *sessionWorld) post(path string, body any, cookie *http.Cookie, header map[string]string) *httptest.ResponseRecorder {
	w.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		w.t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "http://"+w.authority+path, strings.NewReader(string(raw)))
	r.Header.Set("Origin", "http://"+w.authority)
	r.Header.Set("Content-Type", "application/json")
	for name, value := range header {
		if value == "" {
			r.Header.Del(name)
		} else {
			r.Header.Set(name, value)
		}
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r)
	return rec
}

// testBrowser is one signed-in browser profile.
type testBrowser struct {
	w      *sessionWorld
	key    *ecdsa.PrivateKey
	cookie *http.Cookie
	// requestKey is what a page holds in memory and tab storage.
	requestKey string
	serverKey  []byte
}

func (w *sessionWorld) signIn(enroll bool) *testBrowser {
	w.t.Helper()
	code, _, err := w.h.auth.issueBootstrapCode()
	if err != nil {
		w.t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "http://"+w.authority+authBootstrapWebPath+"?code="+code, nil)
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r)
	if rec.Code != http.StatusSeeOther {
		w.t.Fatalf("exchange: %d", rec.Code)
	}
	b := &testBrowser{w: w, cookie: rec.Result().Cookies()[0]}
	body := map[string]string{"claim": strings.TrimPrefix(rec.Header().Get("Location"), "/#aid-claim=")}
	if enroll {
		if b.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			w.t.Fatal(err)
		}
		point, err := b.key.PublicKey.Bytes()
		if err != nil {
			w.t.Fatal(err)
		}
		body["publicKey"] = base64.RawURLEncoding.EncodeToString(point)
	}
	claim := w.post(authClaimAPIPath, body, b.cookie, nil)
	var claimed authClaimResponse
	if claim.Code != http.StatusOK || json.Unmarshal(claim.Body.Bytes(), &claimed) != nil || claimed.SessionKey == "" {
		w.t.Fatalf("claim: %d %s", claim.Code, claim.Body)
	}
	b.requestKey = claimed.SessionKey
	b.serverKey, _ = base64.RawURLEncoding.DecodeString(claimed.ServerKey)
	if enroll != (len(b.serverKey) == 32) {
		w.t.Fatalf("server key: %q", claimed.ServerKey)
	}
	if cookies := claim.Result().Cookies(); enroll {
		if len(cookies) != 1 || cookies[0].Value != b.cookie.Value {
			w.t.Fatal("enrolling did not extend the browser's own cookie")
		}
		b.cookie = cookies[0]
	} else if len(cookies) != 0 {
		w.t.Fatal("a session without a key got a longer cookie")
	}
	return b
}

func (b *testBrowser) signature(authority, challenge string) string {
	b.w.t.Helper()
	digest := sha256.Sum256(resumeMessage(authority, challenge))
	r, s, err := ecdsa.Sign(rand.Reader, b.key, digest[:])
	if err != nil {
		b.w.t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...))
}

func (b *testBrowser) challenge() (string, int) {
	nonce, _, _ := randomSecretToken()
	rec := b.w.post(authChallengeAPIPath, map[string]string{"nonce": nonce}, b.cookie, nil)
	var issued authChallengeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &issued)
	if b.serverKey != nil && rec.Code == http.StatusOK {
		mac := hmac.New(sha256.New, b.serverKey)
		mac.Write([]byte("aid-session-challenge-v1\n" + nonce + "\n" + issued.Challenge))
		if issued.Proof != base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) {
			b.w.t.Fatal("the server did not prove itself to the browser")
		}
	}
	return issued.Challenge, rec.Code
}

// resume is what a page does when its request key is refused.
func (b *testBrowser) resume() bool {
	b.w.t.Helper()
	challenge, code := b.challenge()
	if code != http.StatusOK {
		return false
	}
	rec := b.w.post(authResumeAPIPath, map[string]string{"challenge": challenge, "signature": b.signature(b.w.authority, challenge)}, b.cookie, nil)
	var resumed authClaimResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &resumed) != nil || resumed.SessionKey == "" {
		return false
	}
	b.requestKey = resumed.SessionKey
	return true
}

func (b *testBrowser) authorized() bool {
	r := httptest.NewRequest(http.MethodGet, "http://"+b.w.authority+"/api/v1/snapshot", nil)
	r.AddCookie(b.cookie)
	r.Header.Set(sessionKeyHeader, b.requestKey)
	rec := httptest.NewRecorder()
	b.w.h.ServeHTTP(rec, r)
	return rec.Code == http.StatusOK
}

func (b *testBrowser) logout() int {
	return b.w.post(authLogoutAPIPath, struct{}{}, b.cookie, map[string]string{sessionKeyHeader: b.requestKey}).Code
}

func (w *sessionWorld) revokeAll(nonce string) *httptest.ResponseRecorder {
	ts := w.now.Format(time.RFC3339)
	proof := base64.RawURLEncoding.EncodeToString(computeBootstrapHMAC([]byte(syntheticToken), "aid-auth-revoke-all-v1", w.authority, nonce, ts))
	return w.post(authRevokeAllAPIPath, map[string]string{"nonce": nonce, "timestamp": ts, "proof": proof}, nil, nil)
}

func TestSessionSurvivesRestartWithoutReplayableSecrets(t *testing.T) {
	w := newSessionWorld(t)
	b := w.signIn(true)
	if b.cookie.MaxAge != int(sessionAbsoluteTTL/time.Second) || !b.cookie.HttpOnly || b.cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie does not outlive the browser privately: %+v", b.cookie)
	}
	if !b.authorized() {
		t.Fatal("fresh session refused")
	}
	for _, secret := range []string{b.cookie.Value, b.requestKey, syntheticToken} {
		if strings.Contains(string(w.file.data), secret) {
			t.Fatal("the file holds a raw secret")
		}
	}

	// Everything that crossed the wire before the restart is worthless after it.
	challenge, _ := b.challenge()
	recorded := map[string]string{"challenge": challenge, "signature": b.signature(w.authority, challenge)}
	oldKey := b.requestKey
	w.kill()
	if b.authorized() {
		t.Fatal("a request key outlived its process")
	}
	if rec := w.post(authResumeAPIPath, recorded, b.cookie, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a signature recorded before the restart was accepted: %d", rec.Code)
	}
	if !b.resume() || !b.authorized() {
		t.Fatal("the browser did not stay signed in across a restart")
	}
	newKey := b.requestKey
	if b.requestKey = oldKey; b.authorized() {
		t.Fatal("resuming revived the old request key")
	}
	// A second tab resumes on its own and ends nobody else's key.
	if !b.resume() || !b.authorized() {
		t.Fatal("second tab refused")
	}
	if b.requestKey = newKey; !b.authorized() {
		t.Fatal("a second tab signed the first one out")
	}
}

func TestSessionWithoutSigningKeyStaysInMemory(t *testing.T) {
	w := newSessionWorld(t)
	b := w.signIn(false)
	if w.file.writes != 0 {
		t.Fatal("a session that cannot resume was saved")
	}
	if b.cookie.MaxAge != int(sessionTTL/time.Second) {
		t.Fatalf("cookie outlives its session: %d", b.cookie.MaxAge)
	}
	w.now = w.now.Add(sessionTTL - time.Minute)
	if !b.authorized() {
		t.Fatal("session ended early")
	}
	w.now = w.now.Add(time.Minute)
	if b.authorized() {
		t.Fatal("use extended a session without a signing key")
	}
	b = w.signIn(false)
	if _, code := b.challenge(); code != http.StatusUnauthorized {
		t.Fatalf("challenge for a session without a key: %d", code)
	}
	w.restart()
	if b.authorized() || w.file.writes != 0 {
		t.Fatal("a memory-only session survived a restart")
	}
}

func TestSessionSlidesUpToTheAbsoluteLimit(t *testing.T) {
	w := newSessionWorld(t)
	start := w.now
	b := w.signIn(true)
	for w.now = w.now.Add(sessionIdleTTL - time.Hour); w.now.Sub(start) < sessionAbsoluteTTL; w.now = w.now.Add(sessionIdleTTL - time.Hour) {
		w.restart()
		if !b.resume() || !b.authorized() {
			t.Fatalf("use did not renew the session at %s", w.now.Sub(start))
		}
	}
	w.now = start.Add(sessionAbsoluteTTL - time.Second)
	if !b.authorized() {
		t.Fatal("ended before the absolute limit")
	}
	w.now = start.Add(sessionAbsoluteTTL)
	if b.authorized() || b.resume() {
		t.Fatal("a busy session outlived the absolute limit")
	}

	idle := w.signIn(true)
	w.now = w.now.Add(sessionIdleTTL)
	if idle.authorized() || idle.resume() {
		t.Fatal("an idle session did not expire")
	}
	w.kill()
	if len(w.h.auth.sessions) != 0 {
		t.Fatal("an expired session was loaded")
	}
}

func TestSessionUseRarelyWritesAndNeverCostsARequest(t *testing.T) {
	w := newSessionWorld(t)
	b := w.signIn(true)
	if w.file.writes != 1 {
		t.Fatalf("sign-in wrote %d times", w.file.writes)
	}
	for range 100 {
		w.now = w.now.Add(5 * time.Second)
		if !b.authorized() {
			t.Fatal("refused")
		}
	}
	if w.file.writes != 1 {
		t.Fatalf("polling wrote %d times", w.file.writes)
	}
	w.now = w.now.Add(sessionSaveInterval)
	w.file.writeErr = state.ErrNamesWriteFailed
	if !b.authorized() {
		t.Fatal("a failed save refused a valid request")
	}
	w.file.writeErr = nil
	lastUse := w.now
	w.restart() // the pending use is saved on a clean stop
	if w.file.writes != 2 {
		t.Fatalf("expected one more write on stop, got %d", w.file.writes)
	}
	for _, session := range w.h.auth.sessions {
		if !session.lastSeenAt.Equal(lastUse) {
			t.Fatalf("last use not saved: %s", session.lastSeenAt)
		}
	}
	old := w.h.auth
	old.close()
	if _, err := old.revokeSession(b.cookie.Value); err == nil {
		t.Fatal("a closed store claimed to have saved a revocation")
	}
}

func TestSessionClockSetBackCannotStretchTheLimit(t *testing.T) {
	w := newSessionWorld(t)
	real := w.now
	w.now = real.Add(5 * 365 * 24 * time.Hour)
	b := w.signIn(true)
	w.now = real
	if b.authorized() {
		t.Fatal("a session from the future was accepted")
	}
	w.kill()
	if b.resume() {
		t.Fatal("a saved session from the future was accepted")
	}
}

func TestSessionUseInTheFutureCannotStretchTheIdleLimit(t *testing.T) {
	w := newSessionWorld(t)
	real := w.now
	b := w.signIn(true)
	w.now = real.Add(sessionIdleTTL - time.Hour)
	if !b.authorized() {
		t.Fatal("refused")
	}
	w.now = real.Add(time.Hour)
	if b.authorized() || b.resume() {
		t.Fatal("a last use in the future was accepted")
	}
	w.h.auth.dirty = true
	w.now = real.Add(sessionIdleTTL - time.Hour)
	w.h.auth.close()
	w.now = real.Add(time.Hour)
	w.kill()
	if len(w.h.auth.sessions) != 0 {
		t.Fatal("a saved last use in the future was loaded")
	}
}

func TestSessionCountIsBoundedAndEvictsTheLeastRecentlyUsed(t *testing.T) {
	w := newSessionWorld(t)
	first, second := w.signIn(true), w.signIn(true)
	for range maxSessions - 2 {
		w.now = w.now.Add(time.Second)
		w.signIn(true)
	}
	w.now = w.now.Add(time.Second)
	if !first.authorized() {
		t.Fatal("evicted below the bound")
	}
	w.now = w.now.Add(time.Second)
	newest := w.signIn(true)
	w.kill()
	if len(w.h.auth.sessions) != maxSessions {
		t.Fatalf("saved %d sessions", len(w.h.auth.sessions))
	}
	if len(w.file.data) > state.BrowserSessionsSizeLimit {
		t.Fatalf("a full file is %d bytes", len(w.file.data))
	}
	if second.resume() || !first.resume() || !newest.resume() {
		t.Fatal("eviction did not choose the least recently used session")
	}
	// Request keys of one session are bounded too.
	for range maxSessionKeys * 2 {
		w.now = w.now.Add(2 * time.Second)
		if !first.resume() {
			t.Fatal("resume refused")
		}
	}
	for _, session := range w.h.auth.sessions {
		if len(session.requestKeys) > maxSessionKeys {
			t.Fatalf("%d request keys", len(session.requestKeys))
		}
	}
}

func TestSessionFileProblemsStartSignedOut(t *testing.T) {
	seed := newSessionWorld(t)
	seed.signIn(true)
	good := string(seed.file.data)
	record := good[strings.Index(good, `[{`)+1 : strings.Index(good, `}]`)+1]
	for name, file := range map[string]*memorySessions{
		"missing":        {},
		"empty":          {data: []byte{}},
		"not json":       {data: []byte("\x00\xff{")},
		"truncated":      {data: []byte(good[:len(good)/2])},
		"trailing":       {data: []byte(good + "{}")},
		"schema":         {data: []byte(strings.Replace(good, sessionSchema, "aid-browser-sessions/2", 1))},
		"public key":     {data: []byte(strings.Replace(good, `"publicKey":"B`, `"publicKey":"A`, 1))},
		"too many":       {data: []byte(strings.Replace(good, record, strings.Repeat(record+",", maxSessions)+record, 1))},
		"unknown field":  {data: []byte(strings.Replace(good, `"binding"`, `"extra":1,"binding"`, 1))},
		"unknown record": {data: []byte(strings.Replace(good, `"cookieHash"`, `"extra":1,"cookieHash"`, 1))},
		"repeated field": {data: []byte(strings.Replace(good, `"schema"`, `"schema":"x","schema"`, 1))},
		"other case":     {data: []byte(strings.Replace(good, `"cookieHash"`, `"CookieHash"`, 1))},
		"repeated hash":  {data: []byte(strings.Replace(good, record, record+","+record, 1))},
		"oversized":      {data: []byte(good), loadErr: state.ErrNamesOversize},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSessionWorld(t)
			w.file = file
			w.kill()
			if len(w.h.auth.sessions) != 0 {
				t.Fatal("sessions came from an unusable file")
			}
			// The next sign-in replaces the file and survives again.
			b := w.signIn(true)
			file.loadErr = nil
			w.restart()
			if !b.resume() {
				t.Fatal("the store did not recover")
			}
		})
	}
	t.Run("unsafe until repaired", func(t *testing.T) {
		w := newSessionWorld(t)
		old := w.signIn(true)
		w.file.loadErr, w.file.writeErr = state.ErrNamesUnsafe, state.ErrNamesUnsafe
		w.kill()
		if b := w.signIn(true); !b.authorized() || b.logout() != http.StatusOK {
			t.Fatal("an unsafe file broke signing in or out")
		}
		if rec := w.revokeAll(strings.Repeat("a", 43)); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("revoke-all promised what an untouched file can undo: %d", rec.Code)
		}
		w.file.loadErr, w.file.writeErr = nil, nil
		if rec := w.revokeAll(strings.Repeat("b", 43)); rec.Code != http.StatusOK {
			t.Fatalf("revoke-all after the repair: %d", rec.Code)
		}
		b := w.signIn(true)
		w.restart()
		if old.resume() || !b.resume() {
			t.Fatal("the repaired store does not save")
		}
	})
}

func TestSessionFileIsBoundToTokenAndPort(t *testing.T) {
	w := newSessionWorld(t)
	b := w.signIn(true)
	w.token = strings.Repeat("r", 43)
	w.restart()
	if b.resume() || b.authorized() {
		t.Fatal("a session survived token rotation")
	}

	w = newSessionWorld(t)
	b = w.signIn(true)
	w.authority = "127.0.0.1:8124"
	b.cookie.Name = "aid_session_8124"
	w.restart()
	if b.resume() || b.authorized() {
		t.Fatal("a session followed the dashboard to another port")
	}
}

func TestSessionResumeRefusesReplayAndForeignCallers(t *testing.T) {
	w := newSessionWorld(t)
	b, other := w.signIn(true), w.signIn(true)
	resume := func(who *testBrowser, challenge, signature string) int {
		return w.post(authResumeAPIPath, map[string]string{"challenge": challenge, "signature": signature}, who.cookie, nil).Code
	}

	// A service on another loopback port receives the cookie and nothing else.
	stolen := &testBrowser{w: w, cookie: b.cookie, requestKey: strings.Repeat("x", 43)}
	if stolen.authorized() {
		t.Fatal("the cookie alone authorized a request")
	}
	challenge, code := stolen.challenge()
	if code != http.StatusOK {
		t.Fatalf("challenge: %d", code)
	}
	if got := resume(stolen, challenge, other.signature(w.authority, challenge)); got != http.StatusUnauthorized {
		t.Fatalf("a foreign key resumed the session: %d", got)
	}
	if got := resume(b, challenge, b.signature(w.authority, challenge)); got != http.StatusUnauthorized {
		t.Fatalf("a failed attempt did not spend the challenge: %d", got)
	}
	// A page on another port can only have its own address signed.
	challenge, _ = b.challenge()
	if got := resume(b, challenge, b.signature("127.0.0.1:9000", challenge)); got != http.StatusUnauthorized {
		t.Fatalf("a signature for another port was accepted: %d", got)
	}
	// A challenge belongs to one cookie, works once and expires.
	challenge, _ = b.challenge()
	if got := resume(other, challenge, other.signature(w.authority, challenge)); got != http.StatusUnauthorized {
		t.Fatalf("another session used the challenge: %d", got)
	}
	signature := b.signature(w.authority, challenge)
	if got := resume(b, challenge, signature); got != http.StatusOK {
		t.Fatalf("resume: %d", got)
	}
	if got := resume(b, challenge, signature); got != http.StatusUnauthorized {
		t.Fatalf("replayed resume: %d", got)
	}
	challenge, _ = b.challenge()
	w.now = w.now.Add(sessionChallengeTTL)
	if got := resume(b, challenge, b.signature(w.authority, challenge)); got != http.StatusUnauthorized {
		t.Fatalf("expired challenge: %d", got)
	}

	for _, body := range []any{struct{}{}, map[string]any{"nonce": 7}, map[string]any{"nonce": "short"}, map[string]any{"nonce": strings.Repeat("a", 42) + "\n"}, map[string]any{"nonce": strings.Repeat("A", 43), "extra": 1}} {
		if rec := w.post(authChallengeAPIPath, body, b.cookie, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("challenge for %v: %d", body, rec.Code)
		}
	}
	for _, path := range []string{authChallengeAPIPath, authResumeAPIPath, authRevokeAllAPIPath} {
		for name, test := range map[string]struct {
			header map[string]string
			want   int
		}{
			"no origin":      {map[string]string{"Origin": ""}, http.StatusForbidden},
			"foreign origin": {map[string]string{"Origin": "http://127.0.0.1:9000"}, http.StatusForbidden},
			"bearer":         {map[string]string{"Authorization": "Bearer " + syntheticToken}, http.StatusUnauthorized},
		} {
			if rec := w.post(path, struct{}{}, b.cookie, test.header); rec.Code != test.want {
				t.Errorf("%s with %s: %d", path, name, rec.Code)
			}
		}
		if rec := request(w.h, http.MethodGet, path, sessionAuthority, "", ""); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET %s: %d", path, rec.Code)
		}
	}
	if rec := w.post(authChallengeAPIPath, struct{}{}, nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("challenge without a cookie: %d", rec.Code)
	}
}

// A leaked cookie can spend its own session's budget and nobody else's.
func TestSessionResumeLimitsArePerSession(t *testing.T) {
	w := newSessionWorld(t)
	b, other := w.signIn(true), w.signIn(true)
	pending, _ := other.challenge()
	flood := func() (last int) {
		for range sessionResumeBurst * 3 {
			if _, last = b.challenge(); last != http.StatusOK {
				return last
			}
		}
		return last
	}
	if got := flood(); got != http.StatusTooManyRequests {
		t.Fatalf("unlimited challenges: %d", got)
	}
	for _, session := range w.h.auth.sessions {
		if len(session.challenges) > maxSessionChallenges {
			t.Fatalf("%d pending challenges", len(session.challenges))
		}
	}
	if !b.authorized() {
		t.Fatal("the limit reached ordinary requests")
	}
	if rec := w.post(authResumeAPIPath, map[string]string{"challenge": pending, "signature": other.signature(w.authority, pending)}, other.cookie, nil); rec.Code != http.StatusOK {
		t.Fatalf("a flood on one session blocked another: %d", rec.Code)
	}
	w.now = w.now.Add(time.Second)
	if !b.resume() {
		t.Fatal("the limit did not recover")
	}
	w.now = w.now.Add(time.Hour)
	for range sessionResumeBurst {
		w.post(authResumeAPIPath, map[string]string{"challenge": strings.Repeat("x", 43), "signature": "x"}, b.cookie, nil)
	}
	rec := w.post(authResumeAPIPath, map[string]string{"challenge": strings.Repeat("x", 43), "signature": "x"}, b.cookie, nil)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("unlimited resumes: %d", rec.Code)
	}
}

// The signature is checked without the store's lock, so the session can end
// in between. The hook sits exactly there.
func TestSessionEndedDuringTheSignatureCheckGetsNoKey(t *testing.T) {
	for name, end := range map[string]func(*sessionWorld, *testBrowser){
		"revoked": func(w *sessionWorld, b *testBrowser) {
			if revoked, err := w.h.auth.revokeSession(b.cookie.Value); !revoked || err != nil {
				w.t.Fatal("not revoked", err)
			}
		},
		"expired": func(w *sessionWorld, _ *testBrowser) { w.now = w.now.Add(sessionIdleTTL) },
		"none":    func(*sessionWorld, *testBrowser) {},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSessionWorld(t)
			b := w.signIn(true)
			session := w.h.auth.sessions[sha256.Sum256([]byte(b.cookie.Value))]
			challenge, _ := b.challenge()
			signature := b.signature(w.authority, challenge)
			keys, writes, reached := len(session.requestKeys), 0, false
			w.h.auth.signatureChecked = func() {
				reached = true
				w.now = w.now.Add(time.Minute)
				end(w, b)
				w.h.auth.dirty, writes = false, w.file.writes
			}
			key, ok, err := w.h.auth.resumeSession(b.cookie.Value, w.authority, challenge, signature)
			if !reached || err != nil {
				t.Fatal("the window was not reached", err)
			}
			if name == "none" {
				if !ok || len(session.requestKeys) != keys+1 || !w.h.auth.dirty {
					t.Fatal("an untouched session did not resume")
				}
				return
			}
			if ok || key != "" || len(session.requestKeys) != keys {
				t.Fatal("an ended session got a request key")
			}
			if w.h.auth.dirty || w.file.writes != writes {
				t.Fatal("an ended session was recorded as used")
			}
		})
	}
}

func TestSessionClaimRefusesAMalformedPublicKeyWithoutSpendingTheClaim(t *testing.T) {
	w := newSessionWorld(t)
	code, _, _ := w.h.auth.issueBootstrapCode()
	cookie, claim, _, _ := w.h.auth.exchangeBootstrapCode(code)
	jar := &http.Cookie{Name: "aid_session_8123", Value: cookie}
	offCurve := base64.RawURLEncoding.EncodeToString(append([]byte{4}, make([]byte, 64)...))
	for _, key := range []any{"", "short", offCurve, 7, nil} {
		if rec := w.post(authClaimAPIPath, map[string]any{"claim": claim, "publicKey": key}, jar, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("public key %v: %d", key, rec.Code)
		}
	}
	if rec := w.post(authClaimAPIPath, map[string]any{"claim": claim}, jar, nil); rec.Code != http.StatusOK {
		t.Fatalf("claim after refused keys: %d", rec.Code)
	}
}

func TestSessionLogoutAndRevokeAllReachTheFile(t *testing.T) {
	w := newSessionWorld(t)
	b, other := w.signIn(true), w.signIn(true)

	// A revocation that cannot be saved is reported, not pretended.
	w.file.writeErr = state.ErrNamesWriteFailed
	if rec := w.post(authLogoutAPIPath, struct{}{}, b.cookie, map[string]string{sessionKeyHeader: b.requestKey}); rec.Code != http.StatusServiceUnavailable || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("unsaved logout answered %d", rec.Code)
	}
	if !b.authorized() {
		t.Fatal("a refused logout ended the session")
	}
	w.file.writeErr = nil
	if code := b.logout(); code != http.StatusOK {
		t.Fatalf("logout: %d", code)
	}
	w.kill()
	if b.resume() {
		t.Fatal("a restart revived a logged-out session")
	}
	if !other.resume() {
		t.Fatal("logout ended another browser's session")
	}

	// A visible write of unknown durability revokes, is reported and retried.
	// The browser also loses its cookie then, because a second attempt finds
	// nothing left to revoke.
	w.file.writeErr = state.ErrNamesUncertain
	uncertain := w.post(authLogoutAPIPath, struct{}{}, other.cookie, map[string]string{sessionKeyHeader: other.requestKey})
	if cookies := uncertain.Result().Cookies(); uncertain.Code != http.StatusServiceUnavailable || other.authorized() || len(cookies) != 1 || cookies[0].MaxAge >= 0 {
		t.Fatalf("uncertain logout: %d %v", uncertain.Code, cookies)
	}
	w.file.writeErr = nil
	writes := w.file.writes
	w.restart()
	if w.file.writes != writes+1 || other.resume() {
		t.Fatal("an uncertain revocation was not written again")
	}

	b, other = w.signIn(true), w.signIn(false)
	pending, _, _ := w.h.auth.issueBootstrapCode()
	nonce := strings.Repeat("a", 43)
	rec := w.revokeAll(nonce)
	var answer authRevokeAllResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &answer) != nil || !answer.OK ||
		answer.Proof != base64.RawURLEncoding.EncodeToString(computeBootstrapHMAC([]byte(syntheticToken), "aid-auth-revoke-all-ok-v1", w.authority, nonce, "revoked")) {
		t.Fatalf("revoke-all: %d %s", rec.Code, rec.Body)
	}
	if rec = w.revokeAll(nonce); rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed revoke-all: %d", rec.Code)
	}
	if _, _, ok, _ := w.h.auth.exchangeBootstrapCode(pending); ok {
		t.Fatal("revoke-all left a sign-in under way")
	}
	if b.authorized() || other.authorized() || b.resume() {
		t.Fatal("revoke-all left a session")
	}
	w.kill()
	if b.resume() {
		t.Fatal("a restart revived a session after revoke-all")
	}

	b = w.signIn(true)
	w.file.writeErr = state.ErrNamesWriteFailed
	if rec = w.revokeAll(strings.Repeat("b", 43)); rec.Code != http.StatusServiceUnavailable || b.authorized() {
		t.Fatalf("unsaved revoke-all: %d", rec.Code)
	}
	w.file.writeErr = nil
	if rec = w.revokeAll(strings.Repeat("c", 43)); rec.Code != http.StatusOK {
		t.Fatalf("retried revoke-all: %d", rec.Code)
	}
	w.kill()
	if b.resume() {
		t.Fatal("the retry did not reach the file")
	}
}

// A proof for one operation never authorizes the other.
func TestRevokeAllRefusesABootstrapProof(t *testing.T) {
	w := newSessionWorld(t)
	b := w.signIn(true)
	nonce, ts := strings.Repeat("d", 43), w.now.Format(time.RFC3339)
	proof := base64.RawURLEncoding.EncodeToString(computeBootstrapHMAC([]byte(syntheticToken), "aid-auth-bootstrap-v1", w.authority, nonce, ts))
	if rec := w.post(authRevokeAllAPIPath, map[string]string{"nonce": nonce, "timestamp": ts, "proof": proof}, nil, nil); rec.Code != http.StatusUnauthorized || !b.authorized() {
		t.Fatalf("revoke-all with a bootstrap proof: %d", rec.Code)
	}
}

func TestSessionFileOnDiskIsPrivate(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("sessions are saved on darwin only")
	}
	dir := privateTemp(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, state.BrowserSessionsName)
	w := newSessionWorld(t)
	open := func() {
		w.h.auth = newPersistentAuthStore(func() time.Time { return w.now }, openSessions(dir), w.token, w.authority)
	}
	open()
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatal("opening created the file")
	}
	b := w.signIn(true)
	info, err := os.Lstat(file)
	if err != nil || info.Mode() != 0600 {
		t.Fatalf("mode %v %v", info, err)
	}
	open()
	if !b.resume() {
		t.Fatal("the session was not read back")
	}
	// A file others can read is neither trusted nor overwritten.
	before, _ := os.ReadFile(file)
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	open()
	if b.resume() || !w.signIn(true).authorized() {
		t.Fatal("an unsafe file was trusted or blocked signing in")
	}
	if w.h.auth.revokeAll() == nil {
		t.Fatal("revoke-all claimed to have replaced an unsafe file")
	}
	if after, _ := os.ReadFile(file); string(after) != string(before) {
		t.Fatal("an unsafe file was replaced")
	}
	// Repairing the mode, as the command says, is enough. No restart is needed.
	if err := os.Chmod(file, 0600); err != nil {
		t.Fatal(err)
	}
	if err := w.h.auth.revokeAll(); err != nil {
		t.Fatal(err)
	}
	open()
	if b.resume() {
		t.Fatal("the old session came back")
	}
}

func TestFixtureApplicationKeepsSessionsInMemory(t *testing.T) {
	dir := privateTemp(t)
	file := filepath.Join(dir, state.BrowserSessionsName)
	start := func() *Application {
		app, err := NewApplication(ApplicationConfig{StateDirectory: dir, Fixture: "healthy", Assets: fstest.MapFS{"index.html": {Data: []byte("public")}}})
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	app := start()
	w := &sessionWorld{t: t, now: time.Now(), authority: strings.TrimPrefix(app.URL, "http://"), h: app.server.Handler.(*Handler)}
	b := w.signIn(true)
	if !b.authorized() || !b.resume() {
		t.Fatal("fixture sign-in failed")
	}
	app.Close()
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatal("fixture mode wrote a session file")
	}
	// A file that is already there is neither read nor changed.
	placed := []byte("placed before the fixture run")
	if err := os.WriteFile(file, placed, 0600); err != nil {
		t.Fatal(err)
	}
	app = start()
	w.authority, w.h = strings.TrimPrefix(app.URL, "http://"), app.server.Handler.(*Handler)
	w.signIn(true)
	if err := w.h.auth.revokeAll(); err != nil {
		t.Fatal(err)
	}
	app.Close()
	if got, _ := os.ReadFile(file); string(got) != string(placed) {
		t.Fatal("fixture mode touched the session file")
	}
}
