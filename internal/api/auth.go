package api

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	authBootstrapAPIPath = "/api/v1/auth/bootstrap"
	authClaimAPIPath     = "/api/v1/auth/claim"
	authLogoutAPIPath    = "/api/v1/auth/logout"
	authBootstrapWebPath = "/auth/bootstrap"

	sessionCookiePrefix = "aid_session_"
	sessionKeyHeader    = "X-AID-Session"
	runtimeAuthHeader   = "X-AID-Auth"
	runtimeProofHeader  = "X-AID-Auth-Proof"

	bootstrapCodeTTL     = 60 * time.Second
	bootstrapSkewWindow  = 30 * time.Second
	bootstrapClaimWindow = 15 * time.Second
	maxBootstrapCodes    = 16
	maxUsedNonces        = 64
	sessionCookieTTL     = 24 * time.Hour
	maxSessionCookies    = 64
	bootstrapBodyLimit   = 2048
)

type authBootstrapResponse struct {
	Code      string `json:"code"`
	ExpiresAt string `json:"expiresAt"`
	Proof     string `json:"proof,omitempty"`
}

type authClaimResponse struct {
	SessionKey string `json:"sessionKey"`
}

type authLogoutResponse struct {
	OK bool `json:"ok"`
}

type authSession struct {
	keyHash        [32]byte
	claimHash      [32]byte
	unclaimedKey   string
	claimExpiresAt time.Time
	expiresAt      time.Time
	seq            uint64
}

type authStore struct {
	mu             sync.Mutex
	now            func() time.Time
	nextSeq        uint64
	usedNonces     map[[32]byte]time.Time
	bootstrapCodes map[[32]byte]time.Time
	sessions       map[[32]byte]*authSession
}

func newAuthStore(now func() time.Time) *authStore {
	if now == nil {
		now = time.Now
	}
	return &authStore{
		now:            now,
		usedNonces:     map[[32]byte]time.Time{},
		bootstrapCodes: map[[32]byte]time.Time{},
		sessions:       map[[32]byte]*authSession{},
	}
}

func randomSecretToken() (string, [32]byte, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", [32]byte{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	return token, sha256.Sum256([]byte(token)), nil
}

func pruneExpiredTimes(entries map[[32]byte]time.Time, now time.Time) {
	for k, exp := range entries {
		if !now.Before(exp) {
			delete(entries, k)
		}
	}
}

func evictOldestTime(entries map[[32]byte]time.Time, maxSize int) {
	for len(entries) >= maxSize {
		var oldestKey [32]byte
		var oldestTime time.Time
		first := true
		for k, exp := range entries {
			if first || exp.Before(oldestTime) {
				oldestKey = k
				oldestTime = exp
				first = false
			}
		}
		if first {
			break
		}
		delete(entries, oldestKey)
	}
}

func pruneExpiredSessions(entries map[[32]byte]*authSession, now time.Time) {
	for k, sess := range entries {
		if !now.Before(sess.expiresAt) {
			delete(entries, k)
		} else if sess.unclaimedKey != "" && !now.Before(sess.claimExpiresAt) {
			sess.unclaimedKey = ""
			sess.claimHash = [32]byte{}
		}
	}
}

func evictOldestSession(entries map[[32]byte]*authSession, maxSize int) {
	for len(entries) >= maxSize {
		var oldestKey [32]byte
		var oldestTime time.Time
		first := true
		for k, sess := range entries {
			if first || sess.expiresAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = sess.expiresAt
				first = false
			}
		}
		if first {
			break
		}
		delete(entries, oldestKey)
	}
}

func computeBootstrapHMAC(secret []byte, domain, authority, nonce, detail string) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(domain))
	mac.Write([]byte{'\n'})
	mac.Write([]byte(authority))
	mac.Write([]byte{'\n'})
	mac.Write([]byte(nonce))
	mac.Write([]byte{'\n'})
	mac.Write([]byte(detail))
	return mac.Sum(nil)
}

func (a *authStore) consumeNonce(nonce string) bool {
	if len(nonce) < 32 || len(nonce) > 128 {
		return false
	}
	digest := sha256.Sum256([]byte(nonce))
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	pruneExpiredTimes(a.usedNonces, now)
	if _, exists := a.usedNonces[digest]; exists {
		return false
	}
	evictOldestTime(a.usedNonces, maxUsedNonces)
	a.usedNonces[digest] = now.Add(2 * bootstrapSkewWindow)
	return true
}

func (a *authStore) issueBootstrapCode() (string, time.Time, error) {
	token, digest, err := randomSecretToken()
	if err != nil {
		return "", time.Time{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	pruneExpiredTimes(a.bootstrapCodes, now)
	evictOldestTime(a.bootstrapCodes, maxBootstrapCodes)
	expires := now.Add(bootstrapCodeTTL)
	a.bootstrapCodes[digest] = expires
	return token, expires, nil
}

// exchangeBootstrapCode consumes code atomically (single-use) and creates a
// session bound to an HttpOnly cookie token AND a separate single-use claim
// secret delivered only in the 303 redirect fragment (never in the cookie).
func (a *authStore) exchangeBootstrapCode(code string) (cookieToken, claimSecret string, ok bool, err error) {
	if len(code) < 32 || len(code) > 128 {
		return "", "", false, nil
	}
	digest := sha256.Sum256([]byte(code))
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	pruneExpiredTimes(a.bootstrapCodes, now)
	exp, exists := a.bootstrapCodes[digest]
	if !exists {
		return "", "", false, nil
	}
	delete(a.bootstrapCodes, digest)
	if !now.Before(exp) {
		return "", "", false, nil
	}
	cookieToken, cookieDigest, err := randomSecretToken()
	if err != nil {
		return "", "", false, err
	}
	claimSecret, claimDigest, err := randomSecretToken()
	if err != nil {
		return "", "", false, err
	}
	clientKey, keyDigest, err := randomSecretToken()
	if err != nil {
		return "", "", false, err
	}
	pruneExpiredSessions(a.sessions, now)
	evictOldestSession(a.sessions, maxSessionCookies)
	a.nextSeq++
	a.sessions[cookieDigest] = &authSession{
		keyHash:        keyDigest,
		claimHash:      claimDigest,
		unclaimedKey:   clientKey,
		claimExpiresAt: now.Add(bootstrapClaimWindow),
		expiresAt:      now.Add(sessionCookieTTL),
		seq:            a.nextSeq,
	}
	return cookieToken, claimSecret, true, nil
}

// claimSessionKey atomically hands the origin-scoped session key to a request
// presenting BOTH the HttpOnly cookie AND the separate fragment-delivered claim
// secret within the short bootstrap claim window.
func (a *authStore) claimSessionKey(cookieToken, claimSecret string) (string, bool) {
	if len(cookieToken) < 32 || len(cookieToken) > 128 || len(claimSecret) < 32 || len(claimSecret) > 128 {
		return "", false
	}
	cookieDigest := sha256.Sum256([]byte(cookieToken))
	claimDigest := sha256.Sum256([]byte(claimSecret))
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	pruneExpiredSessions(a.sessions, now)
	sess, ok := a.sessions[cookieDigest]
	if !ok || sess.unclaimedKey == "" || !now.Before(sess.claimExpiresAt) {
		return "", false
	}
	if !hmac.Equal(claimDigest[:], sess.claimHash[:]) {
		return "", false
	}
	key := sess.unclaimedKey
	sess.unclaimedKey = ""
	sess.claimHash = [32]byte{}
	return key, true
}

func (a *authStore) validSession(cookieToken, clientKey string) bool {
	if len(cookieToken) < 32 || len(cookieToken) > 128 || len(clientKey) < 32 || len(clientKey) > 128 {
		return false
	}
	cookieDigest := sha256.Sum256([]byte(cookieToken))
	keyDigest := sha256.Sum256([]byte(clientKey))
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	sess, ok := a.sessions[cookieDigest]
	if !ok {
		return false
	}
	if !now.Before(sess.expiresAt) {
		delete(a.sessions, cookieDigest)
		return false
	}
	return hmac.Equal(keyDigest[:], sess.keyHash[:])
}

// revokeSession removes cookieToken from active sessions and reports whether it
// was the latest issued session (so the caller only expires the browser cookie
// when no newer bootstrap session could be overwritten).
func (a *authStore) revokeSession(cookieToken string) bool {
	if cookieToken == "" || len(cookieToken) > 128 {
		return false
	}
	digest := sha256.Sum256([]byte(cookieToken))
	a.mu.Lock()
	defer a.mu.Unlock()
	sess, ok := a.sessions[digest]
	if !ok {
		return false
	}
	isLatest := sess.seq == a.nextSeq
	delete(a.sessions, digest)
	return isLatest
}

// revokeSessionByKey revokes the session associated with clientKey even when a
// newer bootstrap in another tab has already overwritten the browser cookie.
func (a *authStore) revokeSessionByKey(clientKey string) bool {
	if len(clientKey) < 32 || len(clientKey) > 128 {
		return false
	}
	keyDigest := sha256.Sum256([]byte(clientKey))
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	pruneExpiredSessions(a.sessions, now)
	for cookieDigest, sess := range a.sessions {
		if hmac.Equal(keyDigest[:], sess.keyHash[:]) {
			delete(a.sessions, cookieDigest)
			return true
		}
	}
	return false
}

func (h *Handler) sessionCookieName() string {
	_, port, err := net.SplitHostPort(h.config.Authority)
	if err != nil || port == "" {
		return sessionCookiePrefix + "3140"
	}
	return sessionCookiePrefix + port
}

func (h *Handler) singleSessionCookie(r *http.Request) (string, bool) {
	name := h.sessionCookieName()
	var found string
	count := 0
	for _, c := range r.Cookies() {
		if c.Name == name {
			count++
			found = c.Value
		}
	}
	if count != 1 || found == "" {
		return "", false
	}
	return found, true
}

func singleSessionKeyHeader(r *http.Request) (string, bool) {
	values := r.Header.Values(sessionKeyHeader)
	if len(values) != 1 || values[0] == "" || len(values[0]) > 128 {
		return "", false
	}
	return values[0], true
}

// authorizedCookie requires BOTH the HttpOnly cookie AND the origin-scoped
// X-AID-Session header so a cookie sent across loopback ports (RFC 6265 §8.5)
// cannot authenticate API requests on this authority.
func (h *Handler) authorizedCookie(r *http.Request) bool {
	if h.auth == nil {
		return false
	}
	cookieVal, ok := h.singleSessionCookie(r)
	if !ok {
		return false
	}
	keyVal, ok := singleSessionKeyHeader(r)
	if !ok {
		return false
	}
	return h.auth.validSession(cookieVal, keyVal)
}

// verifyRuntimeAuth validates a mutual HMAC-SHA256 header on GET /api/v1/setup/runtime
// (`X-AID-Auth: v1.<nonce>.<timestamp>.<proof>`), keeping the permanent token
// off the loopback wire during readiness checks.
func (h *Handler) verifyRuntimeAuth(r *http.Request) (string, bool) {
	if h.auth == nil {
		return "", false
	}
	values := r.Header.Values(runtimeAuthHeader)
	if len(values) != 1 {
		return "", false
	}
	parts := strings.Split(values[0], ".")
	if len(parts) != 4 || parts[0] != "v1" {
		return "", false
	}
	nonce, timestamp, proof := parts[1], parts[2], parts[3]
	parsedTime, err := time.Parse(time.RFC3339, timestamp)
	if err != nil {
		return "", false
	}
	now := h.auth.now().UTC()
	delta := now.Sub(parsedTime.UTC())
	if delta < -bootstrapSkewWindow || delta > bootstrapSkewWindow {
		return "", false
	}
	providedMAC, err := base64.RawURLEncoding.Strict().DecodeString(proof)
	if err != nil || len(providedMAC) != sha256.Size {
		return "", false
	}
	expectedMAC := computeBootstrapHMAC(h.rawToken, "aid-setup-runtime-v1", h.config.Authority, nonce, timestamp)
	if !hmac.Equal(providedMAC, expectedMAC) {
		return "", false
	}
	if !h.auth.consumeNonce(nonce) {
		return "", false
	}
	return nonce, true
}

func (h *Handler) runtimeAuthProof(nonce string, body []byte) string {
	sum := sha256.Sum256(bytes.TrimSpace(body))
	return base64.RawURLEncoding.EncodeToString(
		computeBootstrapHMAC(h.rawToken, "aid-setup-runtime-ok-v1", h.config.Authority, nonce, hex.EncodeToString(sum[:])),
	)
}

// issueAuthBootstrap mints a single-use, short-lived loopback bootstrap code.
// Callers authenticate either via mutual HMAC-SHA256 proof (never sending the
// permanent token on the wire) or via explicit Bearer token. Cookie sessions
// are never accepted to mint new bootstrap codes.
func (h *Handler) issueAuthBootstrap(w http.ResponseWriter, r *http.Request) {
	if len(r.Header.Values("Origin")) != 1 {
		h.failure(w, http.StatusForbidden, "origin-required")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	if !jsonContent(r.Header.Values("Content-Type")) {
		h.failure(w, http.StatusUnsupportedMediaType, "unsupported-media-type")
		return
	}
	if len(r.Header.Values("Authorization")) > 0 {
		if !h.authorizedBearer(r) {
			h.unauthorized(w)
			return
		}
		if !h.readEmptyJSONPost(w, r, bootstrapBodyLimit) {
			return
		}
		code, expiresAt, err := h.auth.issueBootstrapCode()
		if err != nil {
			h.failure(w, http.StatusInternalServerError, "randomness-unavailable")
			return
		}
		h.write(w, http.StatusOK, authBootstrapResponse{
			Code:      code,
			ExpiresAt: expiresAt.Format(time.RFC3339),
		})
		return
	}

	// Mutual HMAC-SHA256 proof path (used by `aid open` without sending auth.token).
	members, ok := h.readUnauthenticatedJSONObject(w, r, bootstrapBodyLimit)
	if !ok {
		return
	}
	if len(members) != 3 {
		h.unauthorized(w)
		return
	}
	var nonce, timestamp, proof string
	if json.Unmarshal(members["nonce"], &nonce) != nil ||
		json.Unmarshal(members["timestamp"], &timestamp) != nil ||
		json.Unmarshal(members["proof"], &proof) != nil {
		h.unauthorized(w)
		return
	}
	parsedTime, err := time.Parse(time.RFC3339, timestamp)
	if err != nil {
		h.unauthorized(w)
		return
	}
	now := h.auth.now().UTC()
	delta := now.Sub(parsedTime.UTC())
	if delta < -bootstrapSkewWindow || delta > bootstrapSkewWindow {
		h.unauthorized(w)
		return
	}
	providedMAC, err := base64.RawURLEncoding.Strict().DecodeString(proof)
	if err != nil || len(providedMAC) != sha256.Size {
		h.unauthorized(w)
		return
	}
	expectedMAC := computeBootstrapHMAC(h.rawToken, "aid-auth-bootstrap-v1", h.config.Authority, nonce, timestamp)
	if !hmac.Equal(providedMAC, expectedMAC) {
		h.unauthorized(w)
		return
	}
	if !h.auth.consumeNonce(nonce) {
		h.unauthorized(w)
		return
	}
	code, expiresAt, err := h.auth.issueBootstrapCode()
	if err != nil {
		h.failure(w, http.StatusInternalServerError, "randomness-unavailable")
		return
	}
	replyProof := base64.RawURLEncoding.EncodeToString(
		computeBootstrapHMAC(h.rawToken, "aid-auth-bootstrap-ok-v1", h.config.Authority, nonce, code),
	)
	h.write(w, http.StatusOK, authBootstrapResponse{
		Code:      code,
		ExpiresAt: expiresAt.Format(time.RFC3339),
		Proof:     replyProof,
	})
}

// claimAuthSession hands the origin-scoped session key once to the browser
// page presenting BOTH the newly minted HttpOnly cookie AND the separate
// single-use claim secret delivered in the redirect URL fragment.
func (h *Handler) claimAuthSession(w http.ResponseWriter, r *http.Request) {
	if len(r.Header.Values("Origin")) != 1 {
		h.failure(w, http.StatusForbidden, "origin-required")
		return
	}
	if len(r.Header.Values("Authorization")) > 0 {
		h.unauthorized(w)
		return
	}
	cookieVal, ok := h.singleSessionCookie(r)
	if !ok {
		h.unauthorized(w)
		return
	}
	members, ok := h.readUnauthenticatedJSONObject(w, r, bootstrapBodyLimit)
	if !ok {
		return
	}
	if len(members) != 1 {
		h.unauthorized(w)
		return
	}
	var claimSecret string
	if json.Unmarshal(members["claim"], &claimSecret) != nil || strings.TrimSpace(claimSecret) == "" {
		h.unauthorized(w)
		return
	}
	key, claimed := h.auth.claimSessionKey(cookieVal, claimSecret)
	if !claimed {
		h.unauthorized(w)
		return
	}
	h.write(w, http.StatusOK, authClaimResponse{SessionKey: key})
}

// serveAuthBootstrap exchanges a single-use ?code=... for an HttpOnly,
// SameSite=Strict session cookie bound to 127.0.0.1 and redirects to
// /#aid-claim=<secret> (a URL fragment never sent over HTTP or in cookies).
func (h *Handler) serveAuthBootstrap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		h.methodNotAllowed(w, http.MethodGet)
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	walkthrough, guided := query["walkthrough"]
	delete(query, "walkthrough")
	if err != nil || len(query) != 1 || (guided && (len(walkthrough) != 1 || walkthrough[0] != "1")) {
		h.failure(w, http.StatusBadRequest, "invalid-bootstrap-code")
		return
	}
	codes, present := query["code"]
	if !present || len(codes) != 1 || strings.TrimSpace(codes[0]) == "" {
		h.failure(w, http.StatusBadRequest, "invalid-bootstrap-code")
		return
	}
	cookieToken, claimSecret, ok, err := h.auth.exchangeBootstrapCode(codes[0])
	if err != nil {
		h.failure(w, http.StatusInternalServerError, "randomness-unavailable")
		return
	}
	if !ok {
		h.failure(w, http.StatusUnauthorized, "invalid-bootstrap-code")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     h.sessionCookieName(),
		Value:    cookieToken,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	landing := "/"
	if guided {
		landing = "/?walkthrough=1"
	}
	w.Header().Set("Location", landing+"#aid-claim="+url.QueryEscape(claimSecret))
	w.WriteHeader(http.StatusSeeOther)
}

func (h *Handler) logoutAuth(w http.ResponseWriter, r *http.Request) {
	if h.authorized(r) {
		if !h.readEmptyJSONPost(w, r, bootstrapBodyLimit) {
			return
		}
		clearCookie := true
		if val, ok := h.singleSessionCookie(r); ok && h.auth != nil {
			clearCookie = h.auth.revokeSession(val)
		}
		if clearCookie {
			http.SetCookie(w, &http.Cookie{
				Name:     h.sessionCookieName(),
				Value:    "",
				Path:     "/",
				MaxAge:   -1,
				HttpOnly: true,
				SameSite: http.SameSiteStrictMode,
			})
		}
		h.write(w, http.StatusOK, authLogoutResponse{OK: true})
		return
	}
	// If another tab replaced the browser cookie, still allow this tab's
	// origin-scoped X-AID-Session key to revoke its own server-side session
	// without clearing the newer tab's cookie.
	if len(r.Header.Values("Authorization")) == 0 && h.auth != nil {
		if keyVal, ok := singleSessionKeyHeader(r); ok {
			if len(r.Header.Values("Origin")) != 1 {
				h.failure(w, http.StatusForbidden, "origin-required")
				return
			}
			members, ok := h.readUnauthenticatedJSONObject(w, r, bootstrapBodyLimit)
			if !ok {
				return
			}
			if len(members) != 0 {
				h.failure(w, http.StatusBadRequest, errBadRequest.Error())
				return
			}
			if h.auth.revokeSessionByKey(keyVal) {
				h.write(w, http.StatusOK, authLogoutResponse{OK: true})
				return
			}
		}
	}
	h.unauthorized(w)
}
