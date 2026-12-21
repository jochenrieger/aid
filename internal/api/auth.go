package api

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	authBootstrapAPIPath = "/api/v1/auth/bootstrap"
	authClaimAPIPath     = "/api/v1/auth/claim"
	authLogoutAPIPath    = "/api/v1/auth/logout"
	authChallengeAPIPath = "/api/v1/auth/challenge"
	authResumeAPIPath    = "/api/v1/auth/resume"
	authRevokeAllAPIPath = "/api/v1/auth/revoke-all"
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
	bootstrapBodyLimit   = 2048
)

type authBootstrapResponse struct {
	Code      string `json:"code"`
	ExpiresAt string `json:"expiresAt"`
	Proof     string `json:"proof,omitempty"`
}

type authClaimResponse struct {
	SessionKey string `json:"sessionKey"`
	// ServerKey lets an enrolled browser check this server before it signs.
	ServerKey string `json:"serverKey,omitempty"`
}

type authLogoutResponse struct {
	OK bool `json:"ok"`
	// CookieRevoked tells the page that the session of the cookie it sent has
	// ended, and not only an older one of the same browser.
	CookieRevoked bool `json:"cookieRevoked"`
}

type authChallengeResponse struct {
	Challenge string `json:"challenge"`
	Proof     string `json:"proof"`
}

type authRevokeAllResponse struct {
	OK    bool   `json:"ok"`
	Proof string `json:"proof"`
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

func (h *Handler) sessionCookieName() string {
	_, port, err := net.SplitHostPort(h.config.Authority)
	if err != nil || port == "" {
		return sessionCookiePrefix + "3140"
	}
	return sessionCookiePrefix + port
}

// setSessionCookie sets the browser's session cookie, or expires it for an
// empty token.
func (h *Handler) setSessionCookie(w http.ResponseWriter, token string, lifetime time.Duration) {
	maxAge := int(lifetime / time.Second)
	if token == "" {
		maxAge = -1
	}
	http.SetCookie(w, &http.Cookie{
		Name:     h.sessionCookieName(),
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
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

// readOperatorProof reads {nonce, timestamp, proof} and verifies that the caller
// holds the permanent token without it crossing the wire. Each nonce is
// accepted once and each domain authorizes one operation only.
func (h *Handler) readOperatorProof(w http.ResponseWriter, r *http.Request, domain string) (string, bool) {
	members, ok := h.readUnauthenticatedJSONObject(w, r, bootstrapBodyLimit)
	if !ok {
		return "", false
	}
	if len(members) != 3 {
		h.unauthorized(w)
		return "", false
	}
	var nonce, timestamp, proof string
	if json.Unmarshal(members["nonce"], &nonce) != nil ||
		json.Unmarshal(members["timestamp"], &timestamp) != nil ||
		json.Unmarshal(members["proof"], &proof) != nil {
		h.unauthorized(w)
		return "", false
	}
	parsedTime, err := time.Parse(time.RFC3339, timestamp)
	if err != nil {
		h.unauthorized(w)
		return "", false
	}
	now := h.auth.now().UTC()
	delta := now.Sub(parsedTime.UTC())
	if delta < -bootstrapSkewWindow || delta > bootstrapSkewWindow {
		h.unauthorized(w)
		return "", false
	}
	providedMAC, err := base64.RawURLEncoding.Strict().DecodeString(proof)
	if err != nil || len(providedMAC) != sha256.Size {
		h.unauthorized(w)
		return "", false
	}
	expectedMAC := computeBootstrapHMAC(h.rawToken, domain, h.config.Authority, nonce, timestamp)
	if !hmac.Equal(providedMAC, expectedMAC) {
		h.unauthorized(w)
		return "", false
	}
	if !h.auth.consumeNonce(nonce) {
		h.unauthorized(w)
		return "", false
	}
	return nonce, true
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
	nonce, ok := h.readOperatorProof(w, r, "aid-auth-bootstrap-v1")
	if !ok {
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
	rawKey, enrolls := members["publicKey"]
	if len(members) != 1 && !(enrolls && len(members) == 2) {
		h.unauthorized(w)
		return
	}
	var claimSecret string
	if json.Unmarshal(members["claim"], &claimSecret) != nil || strings.TrimSpace(claimSecret) == "" {
		h.unauthorized(w)
		return
	}
	var publicKey *ecdsa.PublicKey
	if enrolls {
		var encoded string
		if json.Unmarshal(rawKey, &encoded) == nil {
			publicKey = parseSessionPublicKey(encoded)
		}
		if publicKey == nil {
			h.failure(w, http.StatusBadRequest, errBadRequest.Error())
			return
		}
	}
	key, claimed, err := h.auth.claimSessionKey(cookieVal, claimSecret, publicKey)
	if err != nil {
		h.failure(w, http.StatusInternalServerError, "randomness-unavailable")
		return
	}
	if !claimed {
		h.unauthorized(w)
		return
	}
	answer := authClaimResponse{SessionKey: key}
	if publicKey != nil {
		// Only an enrolled session can outlive a day, so only now may the cookie.
		h.setSessionCookie(w, cookieVal, sessionAbsoluteTTL)
		answer.ServerKey = base64.RawURLEncoding.EncodeToString(h.auth.serverKey(cookieVal))
	}
	h.write(w, http.StatusOK, answer)
}

// readSessionCookiePost applies the checks shared by the two resume steps:
// same-origin Origin, no Authorization header, one session cookie and one
// strict JSON object.
func (h *Handler) readSessionCookiePost(w http.ResponseWriter, r *http.Request) (string, map[string]json.RawMessage, bool) {
	if len(r.Header.Values("Origin")) != 1 {
		h.failure(w, http.StatusForbidden, "origin-required")
		return "", nil, false
	}
	cookieVal, ok := h.singleSessionCookie(r)
	if !ok || len(r.Header.Values("Authorization")) > 0 {
		h.unauthorized(w)
		return "", nil, false
	}
	members, ok := h.readUnauthenticatedJSONObject(w, r, bootstrapBodyLimit)
	return cookieVal, members, ok
}

// resumeFailure answers a resume step that ended in an error.
func (h *Handler) resumeFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, errSessionRate) {
		w.Header().Set("Retry-After", "1")
		h.failure(w, http.StatusTooManyRequests, errSessionRate.Error())
		return
	}
	h.failure(w, http.StatusInternalServerError, "randomness-unavailable")
}

// challengeAuthSession starts a resume: it answers a cookie of an enrolled
// session with a single-use challenge for that browser's signing key, and
// proves over the browser's nonce that it holds the permanent token.
func (h *Handler) challengeAuthSession(w http.ResponseWriter, r *http.Request) {
	cookieVal, members, ok := h.readSessionCookiePost(w, r)
	if !ok {
		return
	}
	var nonce string
	if len(members) != 1 || json.Unmarshal(members["nonce"], &nonce) != nil {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	if raw, err := base64.RawURLEncoding.Strict().DecodeString(nonce); err != nil || len(raw) != 32 || len(nonce) != 43 {
		h.failure(w, http.StatusBadRequest, errBadRequest.Error())
		return
	}
	challenge, proof, ok, err := h.auth.issueChallenge(cookieVal, nonce)
	if err != nil {
		h.resumeFailure(w, err)
		return
	}
	if !ok {
		h.unauthorized(w)
		return
	}
	h.write(w, http.StatusOK, authChallengeResponse{Challenge: challenge, Proof: proof})
}

// resumeAuthSession completes a resume: the cookie and a signature over the
// challenge earn a fresh in-memory X-AID-Session key.
func (h *Handler) resumeAuthSession(w http.ResponseWriter, r *http.Request) {
	cookieVal, members, ok := h.readSessionCookiePost(w, r)
	if !ok {
		return
	}
	var challenge, signature string
	if len(members) != 2 ||
		json.Unmarshal(members["challenge"], &challenge) != nil ||
		json.Unmarshal(members["signature"], &signature) != nil {
		h.unauthorized(w)
		return
	}
	key, ok, err := h.auth.resumeSession(cookieVal, h.config.Authority, challenge, signature)
	if err != nil {
		h.resumeFailure(w, err)
		return
	}
	if !ok {
		h.unauthorized(w)
		return
	}
	h.write(w, http.StatusOK, authClaimResponse{SessionKey: key})
}

// revokeAllAuthSessions signs every browser out. Only a holder of the
// permanent token may call it; a browser session may not.
func (h *Handler) revokeAllAuthSessions(w http.ResponseWriter, r *http.Request) {
	if len(r.Header.Values("Origin")) != 1 {
		h.failure(w, http.StatusForbidden, "origin-required")
		return
	}
	if len(r.Header.Values("Authorization")) > 0 {
		h.unauthorized(w)
		return
	}
	nonce, ok := h.readOperatorProof(w, r, "aid-auth-revoke-all-v1")
	if !ok {
		return
	}
	if err := h.auth.revokeAll(); err != nil {
		h.failure(w, http.StatusServiceUnavailable, "session-revocation-not-saved")
		return
	}
	h.write(w, http.StatusOK, authRevokeAllResponse{OK: true, Proof: base64.RawURLEncoding.EncodeToString(
		computeBootstrapHMAC(h.rawToken, "aid-auth-revoke-all-ok-v1", h.config.Authority, nonce, "revoked"),
	)})
}

// serveAuthBootstrap exchanges a single-use ?code=... for an HttpOnly,
// SameSite=Strict session cookie bound to 127.0.0.1 and redirects to
// /#aid-claim=<secret> (a URL fragment never sent over HTTP or in cookies).
// The cookie lasts as long as a session without a signing key; enrolling
// extends it to the absolute cap. The server alone enforces the idle limit.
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
	h.setSessionCookie(w, cookieToken, sessionTTL)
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
		// The request carried this cookie, so it is the one the browser holds
		// now, and it goes unless its session could not be revoked.
		revoked := false
		if val, ok := h.singleSessionCookie(r); ok && h.auth != nil {
			var err error
			revoked, err = h.auth.revokeSession(val)
			if err != nil {
				if revoked {
					h.setSessionCookie(w, "", 0)
				}
				h.failure(w, http.StatusServiceUnavailable, "session-revocation-not-saved")
				return
			}
		}
		h.setSessionCookie(w, "", 0)
		h.write(w, http.StatusOK, authLogoutResponse{OK: true, CookieRevoked: revoked})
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
			revoked, err := h.auth.revokeSessionByKey(keyVal)
			if err != nil {
				h.failure(w, http.StatusServiceUnavailable, "session-revocation-not-saved")
				return
			}
			if revoked {
				h.write(w, http.StatusOK, authLogoutResponse{OK: true})
				return
			}
		}
	}
	h.unauthorized(w)
}
