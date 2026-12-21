package api

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/work"
)

func TestAuthBootstrapCookieLifecycleAndSecurity(t *testing.T) {
	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	h, _ := newHandler(t)
	h.auth = newAuthStore(func() time.Time { return now })

	mintBearer := func(authHeader string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8123/api/v1/auth/bootstrap", strings.NewReader("{}"))
		req.Host = "127.0.0.1:8123"
		req.Header.Set("Origin", "http://127.0.0.1:8123")
		req.Header.Set("Content-Type", "application/json")
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	mintHMAC := func(nonce, ts, proof string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]string{
			"nonce":     nonce,
			"timestamp": ts,
			"proof":     proof,
		})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8123/api/v1/auth/bootstrap", strings.NewReader(string(raw)))
		req.Host = "127.0.0.1:8123"
		req.Header.Set("Origin", "http://127.0.0.1:8123")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Unauthenticated mint is rejected.
	if rec := mintBearer("", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token or proof, got %d", rec.Code)
	}

	// Mutual HMAC-SHA256 minting succeeds without transmitting raw token, and returns verifiable server proof.
	nonce := strings.Repeat("n", 43)
	ts := now.Format(time.RFC3339)
	reqProof := base64.RawURLEncoding.EncodeToString(
		computeBootstrapHMAC([]byte(syntheticToken), "aid-auth-bootstrap-v1", "127.0.0.1:8123", nonce, ts),
	)
	hmacRec := mintHMAC(nonce, ts, reqProof)
	if hmacRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for HMAC bootstrap, got %d: %s", hmacRec.Code, hmacRec.Body.String())
	}
	var hmacIssued authBootstrapResponse
	if err := json.Unmarshal(hmacRec.Body.Bytes(), &hmacIssued); err != nil || hmacIssued.Code == "" || hmacIssued.Proof == "" {
		t.Fatalf("invalid HMAC bootstrap response: %v %s", err, hmacRec.Body.String())
	}
	gotReplyProof, err := base64.RawURLEncoding.Strict().DecodeString(hmacIssued.Proof)
	wantReplyProof := computeBootstrapHMAC([]byte(syntheticToken), "aid-auth-bootstrap-ok-v1", "127.0.0.1:8123", nonce, hmacIssued.Code)
	if err != nil || !hmac.Equal(gotReplyProof, wantReplyProof) {
		t.Fatalf("server reply proof failed verification")
	}

	// Replaying the same HMAC nonce is rejected.
	if rec := mintHMAC(nonce, ts, reqProof); rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed HMAC nonce was accepted: %d", rec.Code)
	}

	// Stale HMAC timestamp outside skew window is rejected.
	oldNonce := strings.Repeat("o", 43)
	oldTS := now.Add(-bootstrapSkewWindow - 5*time.Second).Format(time.RFC3339)
	oldProof := base64.RawURLEncoding.EncodeToString(
		computeBootstrapHMAC([]byte(syntheticToken), "aid-auth-bootstrap-v1", "127.0.0.1:8123", oldNonce, oldTS),
	)
	if rec := mintHMAC(oldNonce, oldTS, oldProof); rec.Code != http.StatusUnauthorized {
		t.Fatalf("stale HMAC timestamp was accepted: %d", rec.Code)
	}

	// Valid Bearer mint returns a one-time code and expiresAt.
	rec := mintBearer("Bearer "+syntheticToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 minting bootstrap code, got %d: %s", rec.Code, rec.Body.String())
	}
	var issued authBootstrapResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &issued); err != nil || issued.Code == "" || issued.ExpiresAt == "" {
		t.Fatalf("invalid bootstrap response: %v %s", err, rec.Body.String())
	}

	// Exchange valid code via GET /auth/bootstrap?code=...
	exchangeReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8123/auth/bootstrap?code="+issued.Code, nil)
	exchangeReq.Host = "127.0.0.1:8123"
	exchangeRec := httptest.NewRecorder()
	h.ServeHTTP(exchangeRec, exchangeReq)
	loc := exchangeRec.Header().Get("Location")
	if exchangeRec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/#aid-claim=") {
		t.Fatalf("expected 303 redirect to /#aid-claim=..., got %d location=%q", exchangeRec.Code, loc)
	}
	claimSecret := strings.TrimPrefix(loc, "/#aid-claim=")
	if len(claimSecret) < 32 {
		t.Fatalf("expected >=32 char claim secret in fragment, got %q", claimSecret)
	}
	cookies := exchangeRec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 session cookie, got %d", len(cookies))
	}
	sessionCookie := cookies[0]
	if sessionCookie.Name != "aid_session_8123" || !sessionCookie.HttpOnly || sessionCookie.SameSite != http.SameSiteStrictMode || sessionCookie.Path != "/" || sessionCookie.Domain != "" {
		t.Fatalf("unexpected cookie attributes: %+v", sessionCookie)
	}
	if sessionCookie.Value == syntheticToken || sessionCookie.Value == claimSecret {
		t.Fatal("session cookie must never contain raw permanent token or claim secret")
	}

	// Single-use: replaying the same bootstrap code must fail with 401 and no cookie.
	replayRec := httptest.NewRecorder()
	h.ServeHTTP(replayRec, exchangeReq)
	if replayRec.Code != http.StatusUnauthorized || len(replayRec.Result().Cookies()) != 0 {
		t.Fatalf("replayed bootstrap code was accepted: %d cookies=%d", replayRec.Code, len(replayRec.Result().Cookies()))
	}

	// Cookie alone WITHOUT X-AID-Session must be rejected (RFC 6265 §8.5 cross-port protection).
	cookieOnlyReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8123/api/v1/snapshot", nil)
	cookieOnlyReq.Host = "127.0.0.1:8123"
	cookieOnlyReq.AddCookie(sessionCookie)
	cookieOnlyRec := httptest.NewRecorder()
	h.ServeHTTP(cookieOnlyRec, cookieOnlyReq)
	if cookieOnlyRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for cookie without X-AID-Session header, got %d", cookieOnlyRec.Code)
	}

	// Claim WITHOUT the separate fragment claim secret must be rejected (prevents cross-port cookie claim).
	noSecretClaimReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8123/api/v1/auth/claim", strings.NewReader("{}"))
	noSecretClaimReq.Host = "127.0.0.1:8123"
	noSecretClaimReq.Header.Set("Origin", "http://127.0.0.1:8123")
	noSecretClaimReq.Header.Set("Content-Type", "application/json")
	noSecretClaimReq.AddCookie(sessionCookie)
	noSecretClaimRec := httptest.NewRecorder()
	h.ServeHTTP(noSecretClaimRec, noSecretClaimReq)
	if noSecretClaimRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 claiming without fragment secret, got %d", noSecretClaimRec.Code)
	}

	// Claim origin-scoped sessionKey once via POST /api/v1/auth/claim with BOTH cookie AND claim secret.
	claimBody, _ := json.Marshal(map[string]string{"claim": claimSecret})
	claimReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8123/api/v1/auth/claim", strings.NewReader(string(claimBody)))
	claimReq.Host = "127.0.0.1:8123"
	claimReq.Header.Set("Origin", "http://127.0.0.1:8123")
	claimReq.Header.Set("Content-Type", "application/json")
	claimReq.AddCookie(sessionCookie)
	claimRec := httptest.NewRecorder()
	h.ServeHTTP(claimRec, claimReq)
	if claimRec.Code != http.StatusOK {
		t.Fatalf("expected 200 claiming sessionKey, got %d: %s", claimRec.Code, claimRec.Body.String())
	}
	var claimed authClaimResponse
	if err := json.Unmarshal(claimRec.Body.Bytes(), &claimed); err != nil || len(claimed.SessionKey) < 32 {
		t.Fatalf("invalid claim response: %v %s", err, claimRec.Body.String())
	}

	// Claim is single-use: a second claim on the same cookie must fail with 401.
	claimAgainReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8123/api/v1/auth/claim", strings.NewReader(string(claimBody)))
	claimAgainReq.Host = "127.0.0.1:8123"
	claimAgainReq.Header.Set("Origin", "http://127.0.0.1:8123")
	claimAgainReq.Header.Set("Content-Type", "application/json")
	claimAgainReq.AddCookie(sessionCookie)
	claimAgainRec := httptest.NewRecorder()
	h.ServeHTTP(claimAgainRec, claimAgainReq)
	if claimAgainRec.Code != http.StatusUnauthorized {
		t.Fatalf("second claim on same cookie was accepted: %d", claimAgainRec.Code)
	}

	// Cookie + X-AID-Session authorizes GET /api/v1/snapshot without Bearer header.
	snapReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8123/api/v1/snapshot", nil)
	snapReq.Host = "127.0.0.1:8123"
	snapReq.Header.Set(sessionKeyHeader, claimed.SessionKey)
	snapReq.AddCookie(sessionCookie)
	snapRec := httptest.NewRecorder()
	h.ServeHTTP(snapRec, snapReq)
	if snapRec.Code != http.StatusOK {
		t.Fatalf("expected 200 with session cookie + X-AID-Session, got %d", snapRec.Code)
	}

	// Wrong X-AID-Session header is rejected even with valid cookie.
	wrongKeyReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8123/api/v1/snapshot", nil)
	wrongKeyReq.Host = "127.0.0.1:8123"
	wrongKeyReq.Header.Set(sessionKeyHeader, strings.Repeat("x", 43))
	wrongKeyReq.AddCookie(sessionCookie)
	wrongKeyRec := httptest.NewRecorder()
	h.ServeHTTP(wrongKeyRec, wrongKeyReq)
	if wrongKeyRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong X-AID-Session, got %d", wrongKeyRec.Code)
	}

	// Explicit invalid Authorization header must NOT fall back to a valid cookie + session key.
	badAuthReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8123/api/v1/snapshot", nil)
	badAuthReq.Host = "127.0.0.1:8123"
	badAuthReq.Header.Set("Authorization", "Bearer wrong")
	badAuthReq.Header.Set(sessionKeyHeader, claimed.SessionKey)
	badAuthReq.AddCookie(sessionCookie)
	badAuthRec := httptest.NewRecorder()
	h.ServeHTTP(badAuthRec, badAuthReq)
	if badAuthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when explicit Authorization header is invalid, got %d", badAuthRec.Code)
	}

	// Duplicate session cookies must be rejected.
	dupReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8123/api/v1/snapshot", nil)
	dupReq.Host = "127.0.0.1:8123"
	dupReq.Header.Set(sessionKeyHeader, claimed.SessionKey)
	dupReq.AddCookie(sessionCookie)
	dupReq.AddCookie(sessionCookie)
	dupRec := httptest.NewRecorder()
	h.ServeHTTP(dupRec, dupReq)
	if dupRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on duplicate session cookies, got %d", dupRec.Code)
	}

	// Cookie session alone cannot mint new bootstrap codes.
	if rec := mintBearer("", sessionCookie); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected cookie session to be refused by /api/v1/auth/bootstrap, got %d", rec.Code)
	}

	// Logout revokes the cookie on the server and clears it.
	logoutReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8123/api/v1/auth/logout", strings.NewReader("{}"))
	logoutReq.Host = "127.0.0.1:8123"
	logoutReq.Header.Set("Origin", "http://127.0.0.1:8123")
	logoutReq.Header.Set("Content-Type", "application/json")
	logoutReq.Header.Set(sessionKeyHeader, claimed.SessionKey)
	logoutReq.AddCookie(sessionCookie)
	logoutRec := httptest.NewRecorder()
	h.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on logout, got %d", logoutRec.Code)
	}
	cleared := logoutRec.Result().Cookies()
	if len(cleared) != 1 || cleared[0].MaxAge >= 0 || cleared[0].Name != "aid_session_8123" {
		t.Fatalf("expected cookie clear header, got %+v", cleared)
	}

	// Revoked session cookie is rejected immediately.
	afterLogoutRec := httptest.NewRecorder()
	h.ServeHTTP(afterLogoutRec, snapReq)
	if afterLogoutRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", afterLogoutRec.Code)
	}

	// Expired bootstrap code is rejected.
	rec2 := mintBearer("Bearer "+syntheticToken, nil)
	var issued2 authBootstrapResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &issued2); err != nil {
		t.Fatal(err)
	}
	now = now.Add(bootstrapCodeTTL + time.Second)
	expReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8123/auth/bootstrap?code="+issued2.Code, nil)
	expReq.Host = "127.0.0.1:8123"
	expRec := httptest.NewRecorder()
	h.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired bootstrap code, got %d", expRec.Code)
	}

	// Logout with an overwritten cookie still revokes the older session via X-AID-Session without clearing the newer cookie.
	mintAndClaim := func() (*http.Cookie, string) {
		r := mintBearer("Bearer "+syntheticToken, nil)
		var b authBootstrapResponse
		_ = json.Unmarshal(r.Body.Bytes(), &b)
		exReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8123/auth/bootstrap?code="+b.Code, nil)
		exReq.Host = "127.0.0.1:8123"
		exRec := httptest.NewRecorder()
		h.ServeHTTP(exRec, exReq)
		secret := strings.TrimPrefix(exRec.Header().Get("Location"), "/#aid-claim=")
		cookie := exRec.Result().Cookies()[0]
		cb, _ := json.Marshal(map[string]string{"claim": secret})
		clReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8123/api/v1/auth/claim", strings.NewReader(string(cb)))
		clReq.Host = "127.0.0.1:8123"
		clReq.Header.Set("Origin", "http://127.0.0.1:8123")
		clReq.Header.Set("Content-Type", "application/json")
		clReq.AddCookie(cookie)
		clRec := httptest.NewRecorder()
		h.ServeHTTP(clRec, clReq)
		var cr authClaimResponse
		_ = json.Unmarshal(clRec.Body.Bytes(), &cr)
		return cookie, cr.SessionKey
	}
	cookieA, keyA := mintAndClaim()
	cookieB, keyB := mintAndClaim()
	// Tab A logs out while browser jar holds cookieB; session A must be revoked and cookieB kept intact.
	outAReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8123/api/v1/auth/logout", strings.NewReader("{}"))
	outAReq.Host = "127.0.0.1:8123"
	outAReq.Header.Set("Origin", "http://127.0.0.1:8123")
	outAReq.Header.Set("Content-Type", "application/json")
	outAReq.Header.Set(sessionKeyHeader, keyA)
	outAReq.AddCookie(cookieB)
	outARec := httptest.NewRecorder()
	h.ServeHTTP(outARec, outAReq)
	if outARec.Code != http.StatusOK || len(outARec.Result().Cookies()) != 0 || !strings.Contains(outARec.Body.String(), `"cookieRevoked":false`) {
		t.Fatalf("expected 200 without clearing newer cookie, got %d cookies=%d", outARec.Code, len(outARec.Result().Cookies()))
	}
	// Session A is revoked; Session B remains valid.
	if h.auth.validSession(cookieA.Value, keyA) {
		t.Fatal("session A remained valid after key-based logout")
	}
	if !h.auth.validSession(cookieB.Value, keyB) {
		t.Fatal("session B was wrongly revoked when session A logged out")
	}
	// Another browser C logs out after session D was created elsewhere: session C is revoked and C's own cookie is expired.
	cookieC, keyC := mintAndClaim()
	cookieD, keyD := mintAndClaim()
	outCReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8123/api/v1/auth/logout", strings.NewReader("{}"))
	outCReq.Host = "127.0.0.1:8123"
	outCReq.Header.Set("Origin", "http://127.0.0.1:8123")
	outCReq.Header.Set("Content-Type", "application/json")
	outCReq.Header.Set(sessionKeyHeader, keyC)
	outCReq.AddCookie(cookieC)
	outCRec := httptest.NewRecorder()
	h.ServeHTTP(outCRec, outCReq)
	if cookies := outCRec.Result().Cookies(); outCRec.Code != http.StatusOK || len(cookies) != 1 || cookies[0].MaxAge >= 0 || !strings.Contains(outCRec.Body.String(), `"cookieRevoked":true`) {
		t.Fatalf("logout left the browser's own cookie: code=%d cookies=%+v", outCRec.Code, cookies)
	}
	if h.auth.validSession(cookieC.Value, keyC) || !h.auth.validSession(cookieD.Value, keyD) {
		t.Fatal("older logout did not isolate revocation to session C")
	}
}

func TestSetupRuntimeMutualHMACAuth(t *testing.T) {
	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	h, _ := newHandler(t)
	h.auth = newAuthStore(func() time.Time { return now })
	none := "none"
	noneCtx := work.NoneContext()
	h.config.SetupRuntime = func() SetupRuntime {
		return SetupRuntime{
			Schema:                SetupRuntimeSchema,
			Mode:                  none,
			CatalogueContext:      &noneCtx,
			RegistrationConfirmed: true,
		}
	}
	nonce := strings.Repeat("r", 43)
	ts := now.Format(time.RFC3339)
	reqProof := base64.RawURLEncoding.EncodeToString(
		computeBootstrapHMAC([]byte(syntheticToken), "aid-setup-runtime-v1", "127.0.0.1:8123", nonce, ts),
	)
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8123/api/v1/setup/runtime", nil)
	req.Host = "127.0.0.1:8123"
	req.Header.Set(runtimeAuthHeader, "v1."+nonce+"."+ts+"."+reqProof)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on mutual HMAC setup/runtime, got %d: %s", rec.Code, rec.Body.String())
	}
	wantProof := h.runtimeAuthProof(nonce, rec.Body.Bytes())
	if got := rec.Header().Get(runtimeProofHeader); got != wantProof {
		t.Fatalf("reply proof mismatch: got %q, want %q", got, wantProof)
	}
	// Replay of the same nonce must be rejected.
	replayRec := httptest.NewRecorder()
	h.ServeHTTP(replayRec, req)
	if replayRec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed setup/runtime HMAC nonce was accepted: %d", replayRec.Code)
	}
}

func TestAuthBootstrapWalkthroughQuery(t *testing.T) {
	h, _ := newHandler(t)
	code, _, err := h.auth.issueBootstrapCode()
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"&extra=1", "&walkthrough=", "&walkthrough=2", "&walkthrough=1&extra=1", "&walkthrough=1&walkthrough=1", "&code=x&walkthrough=1", "&walkthrough=1"} {
		r := httptest.NewRequest(http.MethodGet, prefsOrigin+authBootstrapWebPath+"?code="+code+suffix, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if suffix == "&walkthrough=1" {
			if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/?walkthrough=1#aid-claim=") {
				t.Fatal("valid walkthrough marker did not survive exchange")
			}
		} else if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid-bootstrap-code") {
			t.Errorf("invalid query suffix %q returned %d", suffix, rec.Code)
		}
	}
}
