package api

import (
	"cmp"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"sync"
	"time"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/privatestore"
	"github.com/jochenrieger/aid/internal/state"
)

// A signed-in browser holds three things: the HttpOnly cookie, an
// origin-scoped X-AID-Session request key, and (when it can keep one) a
// non-extractable P-256 signing key.
//
// Request keys live in memory on both sides and die with this process. What
// outlives a restart is the session record: the cookie's digest and the
// browser's public key. After a restart the page signs a fresh single-use
// challenge to earn a new request key, so nothing recorded before a restart,
// and nothing in the file, can be replayed against the later process.
//
// This is no defence against a live relay. The transport is plain HTTP, so
// another local account that takes the port while AID is not listening can keep
// a page's connection, pass a resume through to the real AID once it is back
// and hold a working cookie and request key. See SECURITY.md.
const (
	// sessionTTL bounds a session without a signing key, which also ends with
	// the process.
	sessionTTL = 24 * time.Hour
	// sessionIdleTTL ends an enrolled session that nobody used; 30 days
	// outlasts a holiday. sessionAbsoluteTTL ends it however busy it was, so a
	// copied browser profile stops working within a quarter.
	sessionIdleTTL     = 30 * 24 * time.Hour
	sessionAbsoluteTTL = 90 * 24 * time.Hour
	// sessionSaveInterval bounds how often use alone rewrites the file. A
	// crash can shorten the idle window by this much, never extend it.
	sessionSaveInterval = 24 * time.Hour
	// sessionClockTolerance ends sessions created or used further in the future,
	// so a clock that was wrong for a while cannot stretch either limit.
	sessionClockTolerance = 24 * time.Hour

	maxSessions          = 64
	maxSessionKeys       = 32
	maxSessionChallenges = 16
	sessionChallengeTTL  = 30 * time.Second
	// Each session may start, and may finish, this many resumes at once (one per
	// open tab after a restart) and then one more per second.
	sessionResumeBurst = 32

	sessionSchema          = "aid-browser-sessions/1"
	sessionResumeDomain    = "aid-session-resume-v1"
	sessionChallengeDomain = "aid-session-challenge-v1"
	sessionServerKeyDomain = "aid-session-server-key-v1"
)

var (
	errSessionsNotSaved = errors.New("browser-sessions-not-saved")
	errSessionRate      = errors.New("rate-limited")
)

// resumeRate is a token bucket. Its zero value is a full one.
type resumeRate struct {
	used float64
	at   time.Time
}

func (r *resumeRate) allow(now time.Time) bool {
	if elapsed := now.Sub(r.at).Seconds(); elapsed > 0 {
		r.used = max(0, r.used-elapsed)
	}
	r.at = now
	if r.used+1 > sessionResumeBurst {
		return false
	}
	r.used++
	return true
}

type authSession struct {
	// requestKeys maps the digest of each issued X-AID-Session key to its last
	// use. Every tab that resumes gets its own.
	requestKeys map[[32]byte]time.Time
	// claimHash is pending until claimExpiresAt; a claimed or expired session
	// has a zero claimExpiresAt.
	claimHash      [32]byte
	claimExpiresAt time.Time
	// publicKey is nil until the browser enrolls. Only enrolled sessions slide
	// and are saved.
	publicKey  *ecdsa.PublicKey
	createdAt  time.Time
	lastSeenAt time.Time
	seq        uint64
	// challenges holds the digests of this session's pending challenges. They
	// and the limits are per session, so a leaked cookie cannot crowd out
	// another browser.
	challenges map[[32]byte]time.Time
	issueRate  resumeRate
	resumeRate resumeRate
}

func newAuthSession() *authSession {
	return &authSession{requestKeys: map[[32]byte]time.Time{}, challenges: map[[32]byte]time.Time{}}
}

func (s *authSession) live(now time.Time) bool {
	if latest := now.Add(sessionClockTolerance); s.createdAt.After(latest) || s.lastSeenAt.After(latest) {
		return false
	}
	if s.publicKey == nil {
		return now.Before(s.createdAt.Add(sessionTTL))
	}
	return now.Before(s.createdAt.Add(sessionAbsoluteTTL)) && now.Before(s.lastSeenAt.Add(sessionIdleTTL))
}

// addRequestKey mints one X-AID-Session key and keeps only its digest.
func (s *authSession) addRequestKey(now time.Time) (string, error) {
	key, digest, err := randomSecretToken()
	if err != nil {
		return "", err
	}
	evictOldestTime(s.requestKeys, maxSessionKeys)
	s.requestKeys[digest] = now
	return key, nil
}

type authStore struct {
	mu             sync.Mutex
	now            func() time.Time
	nextSeq        uint64
	usedNonces     map[[32]byte]time.Time
	bootstrapCodes map[[32]byte]time.Time
	sessions       map[[32]byte]*authSession

	// serverKeySecret derives the keys that prove this server to a browser.
	serverKeySecret []byte
	// persistence is nil when sessions are kept in memory only.
	persistence privatestore.Persistence
	binding     string
	// unusable reports a file that could not be read and may hold sessions.
	// Sessions then stay in memory until revokeAll manages to replace it.
	unusable bool
	// dirty reports changes the file does not hold yet, or holds without
	// known durability.
	dirty   bool
	savedAt time.Time
	closed  bool
	// signatureChecked runs in resumeSession between the signature check and the
	// second look at the session. Only tests set it.
	signatureChecked func()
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

// newPersistentAuthStore reads the saved sessions once. A missing, corrupt,
// oversized or unsafe file, or one written under another token or port, is no
// sessions: the browsers sign in again and the dashboard starts normally.
//
// It does not use privatestore.Core, whose contract is the opposite: that
// keeps an unreadable document unavailable so that a user's edits are never
// overwritten. Sessions are disposable, and refusing to write them would make
// revocation impossible.
func newPersistentAuthStore(now func() time.Time, persistence privatestore.Persistence, token, authority string) *authStore {
	a := newAuthStore(now)
	a.serverKeySecret = deriveKey([]byte(token), sessionServerKeyDomain, authority)
	if persistence == nil {
		return a
	}
	a.persistence = persistence
	a.binding = sessionBinding(token, authority)
	data, exists, err := persistence.Load()
	if err != nil && !errors.Is(err, state.ErrNamesOversize) {
		a.unusable = true
		return a
	}
	if err != nil || !exists {
		return a
	}
	current := a.now().UTC()
	for _, record := range parseSessions(data, a.binding) {
		if !record.session.live(current) {
			continue
		}
		a.nextSeq++
		record.session.seq = a.nextSeq
		a.sessions[record.cookie] = record.session
		if a.savedAt.IsZero() || record.session.lastSeenAt.Before(a.savedAt) {
			a.savedAt = record.session.lastSeenAt
		}
	}
	return a
}

// sessionFile is browser-sessions.json in a private state directory. It is
// checked again on every use, so permissions the user repaired are noticed by
// the next `aid open --revoke-all` without a restart.
type sessionFile struct{ directory string }

func (f sessionFile) Load() ([]byte, bool, error) {
	file, err := state.OpenBrowserSessions(f.directory)
	if err != nil {
		return nil, false, err
	}
	return file.Load()
}

func (f sessionFile) Replace(content []byte) error {
	file, err := state.OpenBrowserSessions(f.directory)
	if err != nil {
		return err
	}
	return file.Replace(content)
}

// openSessions names the session file of the caller's locked state directory,
// or nothing on a platform that keeps no private documents.
func openSessions(directory string) privatestore.Persistence {
	if !state.NamesPersistent() {
		return nil
	}
	return sessionFile{directory}
}

func deriveKey(secret []byte, domain, detail string) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(domain + "\n" + detail))
	return mac.Sum(nil)
}

// serverKey is the key with which this server proves itself to one browser. It
// follows from the permanent token, the port and the cookie, so a restarted
// server knows it without storing it.
func (a *authStore) serverKey(cookieToken string) []byte {
	digest := sha256.Sum256([]byte(cookieToken))
	return deriveKey(a.serverKeySecret, sessionServerKeyDomain, base64.RawURLEncoding.EncodeToString(digest[:]))
}

// sessionBinding ties the file to the permanent token, so replacing the token
// signs every browser out, and to the port: another program may own the old
// port later, and with it the origin that holds the browsers' signing keys.
func sessionBinding(token, authority string) string {
	return base64.RawURLEncoding.EncodeToString(deriveKey([]byte(token), sessionSchema, authority))
}

// sessionDocument is the whole file. It holds no secret: a cookie digest
// cannot be turned into the cookie, and a public key cannot sign.
type sessionDocument struct {
	Schema   string          `json:"schema"`
	Binding  string          `json:"binding"`
	Sessions []sessionRecord `json:"sessions"`
}

type sessionRecord struct {
	CookieHash string    `json:"cookieHash"`
	PublicKey  string    `json:"publicKey"`
	CreatedAt  time.Time `json:"createdAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
}

type savedSession struct {
	cookie  [32]byte
	session *authSession
}

// parseSessions accepts the exact document or nothing.
func parseSessions(data []byte, binding string) []savedSession {
	var schema, savedBinding string
	var records []json.RawMessage
	members, err := names.StrictObject(data)
	if err != nil || !names.HasMembers(members, "schema", "binding", "sessions") ||
		json.Unmarshal(members["schema"], &schema) != nil || schema != sessionSchema ||
		json.Unmarshal(members["binding"], &savedBinding) != nil || !hmac.Equal([]byte(savedBinding), []byte(binding)) ||
		json.Unmarshal(members["sessions"], &records) != nil || len(records) > maxSessions {
		return nil
	}
	saved := make([]savedSession, 0, len(records))
	seen := map[[32]byte]bool{}
	for _, raw := range records {
		var record sessionRecord
		members, err := names.StrictObject(raw)
		if err != nil || !names.HasMembers(members, "cookieHash", "publicKey", "createdAt", "lastSeenAt") || json.Unmarshal(raw, &record) != nil {
			return nil
		}
		digest, err := base64.RawURLEncoding.Strict().DecodeString(record.CookieHash)
		publicKey := parseSessionPublicKey(record.PublicKey)
		if err != nil || len(digest) != sha256.Size || seen[[32]byte(digest)] || publicKey == nil ||
			record.CreatedAt.IsZero() || record.LastSeenAt.Before(record.CreatedAt) {
			return nil
		}
		seen[[32]byte(digest)] = true
		session := newAuthSession()
		session.publicKey, session.createdAt, session.lastSeenAt = publicKey, record.CreatedAt.UTC(), record.LastSeenAt.UTC()
		saved = append(saved, savedSession{cookie: [32]byte(digest), session: session})
	}
	return saved
}

// saveLocked replaces the file with the enrolled sessions except omit. On
// ErrNamesUncertain the new content is visible, so the caller may adopt it,
// and dirty schedules another attempt. The caller holds mu.
func (a *authStore) saveLocked(now time.Time, omit *authSession) error {
	if a.persistence == nil || a.unusable {
		return nil
	}
	return a.replaceLocked(now, omit)
}

// replaceLocked is saveLocked for a file that is known to be replaceable, or
// that the caller wants to try.
func (a *authStore) replaceLocked(now time.Time, omit *authSession) error {
	if a.closed {
		return errSessionsNotSaved
	}
	enrolled := make([]savedSession, 0, len(a.sessions))
	for cookie, session := range a.sessions {
		if session != omit && session.publicKey != nil && session.live(now) {
			enrolled = append(enrolled, savedSession{cookie, session})
		}
	}
	slices.SortFunc(enrolled, func(x, y savedSession) int { return cmp.Compare(x.session.seq, y.session.seq) })
	document := sessionDocument{Schema: sessionSchema, Binding: a.binding, Sessions: make([]sessionRecord, 0, len(enrolled))}
	for _, entry := range enrolled {
		point, err := entry.session.publicKey.Bytes()
		if err != nil {
			return errSessionsNotSaved
		}
		document.Sessions = append(document.Sessions, sessionRecord{
			CookieHash: base64.RawURLEncoding.EncodeToString(entry.cookie[:]),
			PublicKey:  base64.RawURLEncoding.EncodeToString(point),
			CreatedAt:  entry.session.createdAt,
			LastSeenAt: entry.session.lastSeenAt,
		})
	}
	data, err := json.Marshal(document)
	if err != nil {
		return errSessionsNotSaved
	}
	err = a.persistence.Replace(append(data, '\n'))
	a.savedAt, a.dirty = now, err != nil
	return err
}

// touchLocked records authenticated use. The file follows at most once per
// sessionSaveInterval; a failed write costs no request and is retried later.
func (a *authStore) touchLocked(session *authSession, now time.Time) {
	if !now.After(session.lastSeenAt) {
		return
	}
	session.lastSeenAt = now
	if session.publicKey == nil {
		return
	}
	a.dirty = true
	if now.Sub(a.savedAt) >= sessionSaveInterval {
		_ = a.saveLocked(now, nil)
	}
}

// close saves what is pending and ends writing. The caller still holds the
// instance lock.
func (a *authStore) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dirty && !a.closed {
		_ = a.saveLocked(a.now().UTC(), nil)
	}
	a.closed = true
}

func (a *authStore) pruneSessionsLocked(now time.Time) {
	for cookie, session := range a.sessions {
		if !session.live(now) {
			delete(a.sessions, cookie)
		} else if !now.Before(session.claimExpiresAt) {
			session.claimHash, session.claimExpiresAt = [32]byte{}, time.Time{}
		}
	}
}

func (a *authStore) evictSessionsLocked() {
	for len(a.sessions) >= maxSessions {
		var oldest [32]byte
		var found *authSession
		for cookie, session := range a.sessions {
			if found == nil || session.lastSeenAt.Before(found.lastSeenAt) ||
				(session.lastSeenAt.Equal(found.lastSeenAt) && session.seq < found.seq) {
				oldest, found = cookie, session
			}
		}
		delete(a.sessions, oldest)
		a.dirty = a.dirty || found.publicKey != nil
	}
}

func validSecretLength(secret string) bool { return len(secret) >= 32 && len(secret) <= 128 }

// sessionLocked finds the live session of a cookie. The caller holds mu.
func (a *authStore) sessionLocked(cookieToken string, now time.Time) (*authSession, bool) {
	if !validSecretLength(cookieToken) {
		return nil, false
	}
	session, ok := a.sessions[sha256.Sum256([]byte(cookieToken))]
	return session, ok && session.live(now)
}

// exchangeBootstrapCode consumes code atomically (single-use) and creates a
// session bound to an HttpOnly cookie token AND a separate single-use claim
// secret delivered only in the 303 redirect fragment (never in the cookie).
func (a *authStore) exchangeBootstrapCode(code string) (cookieToken, claimSecret string, ok bool, err error) {
	if !validSecretLength(code) {
		return "", "", false, nil
	}
	digest := sha256.Sum256([]byte(code))
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	pruneExpiredTimes(a.bootstrapCodes, now)
	if _, exists := a.bootstrapCodes[digest]; !exists {
		return "", "", false, nil
	}
	delete(a.bootstrapCodes, digest)
	cookieToken, cookieDigest, err := randomSecretToken()
	if err != nil {
		return "", "", false, err
	}
	claimSecret, claimDigest, err := randomSecretToken()
	if err != nil {
		return "", "", false, err
	}
	a.pruneSessionsLocked(now)
	a.evictSessionsLocked()
	a.nextSeq++
	session := newAuthSession()
	session.claimHash, session.claimExpiresAt = claimDigest, now.Add(bootstrapClaimWindow)
	session.createdAt, session.lastSeenAt, session.seq = now, now, a.nextSeq
	a.sessions[cookieDigest] = session
	return cookieToken, claimSecret, true, nil
}

// claimSessionKey atomically hands the first origin-scoped request key to a
// request presenting BOTH the HttpOnly cookie AND the separate
// fragment-delivered claim secret within the short bootstrap claim window. A
// publicKey enrolls the browser, which makes the session slide and persist. A
// failed save still signs in: the session then ends with this process unless a
// later save succeeds.
func (a *authStore) claimSessionKey(cookieToken, claimSecret string, publicKey *ecdsa.PublicKey) (string, bool, error) {
	if !validSecretLength(claimSecret) {
		return "", false, nil
	}
	claimDigest := sha256.Sum256([]byte(claimSecret))
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	a.pruneSessionsLocked(now)
	session, ok := a.sessionLocked(cookieToken, now)
	if !ok || session.claimExpiresAt.IsZero() || !hmac.Equal(claimDigest[:], session.claimHash[:]) {
		return "", false, nil
	}
	key, err := session.addRequestKey(now)
	if err != nil {
		return "", false, err
	}
	session.claimHash, session.claimExpiresAt = [32]byte{}, time.Time{}
	if publicKey != nil {
		session.publicKey = publicKey
		_ = a.saveLocked(now, nil)
	}
	return key, true, nil
}

// issueChallenge starts a resume of an enrolled session. The challenge lives
// in this process only, belongs to one session and works once. The proof over
// the browser's nonce shows that the answer came from a holder of the token.
func (a *authStore) issueChallenge(cookieToken, nonce string) (challenge, proof string, ok bool, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	session, live := a.sessionLocked(cookieToken, now)
	if !live || session.publicKey == nil {
		return "", "", false, nil
	}
	if !session.issueRate.allow(now) {
		return "", "", false, errSessionRate
	}
	challenge, digest, err := randomSecretToken()
	if err != nil {
		return "", "", false, err
	}
	pruneExpiredTimes(session.challenges, now)
	evictOldestTime(session.challenges, maxSessionChallenges)
	session.challenges[digest] = now.Add(sessionChallengeTTL)
	mac := deriveKey(a.serverKey(cookieToken), sessionChallengeDomain, nonce+"\n"+challenge)
	return challenge, base64.RawURLEncoding.EncodeToString(mac), true, nil
}

// resumeSession trades a signed challenge for a new request key. The challenge
// is spent whether or not the signature is good. The signature is checked
// without holding the lock every request needs, so the session is looked up
// again afterwards: it may have been revoked meanwhile.
func (a *authStore) resumeSession(cookieToken, authority, challenge, signature string) (string, bool, error) {
	session, err := a.spendChallenge(cookieToken, challenge)
	if err != nil || session == nil {
		return "", false, err
	}
	// The key of an enrolled session never changes.
	if !validResumeSignature(session.publicKey, authority, challenge, signature) {
		return "", false, nil
	}
	if a.signatureChecked != nil {
		a.signatureChecked()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	if current, live := a.sessionLocked(cookieToken, now); !live || current != session {
		return "", false, nil
	}
	key, err := session.addRequestKey(now)
	if err != nil {
		return "", false, err
	}
	a.touchLocked(session, now)
	return key, true, nil
}

// spendChallenge returns the enrolled session whose pending challenge this was.
func (a *authStore) spendChallenge(cookieToken, challenge string) (*authSession, error) {
	if !validSecretLength(challenge) {
		return nil, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	session, live := a.sessionLocked(cookieToken, now)
	if !live || session.publicKey == nil {
		return nil, nil
	}
	if !session.resumeRate.allow(now) {
		return nil, errSessionRate
	}
	pruneExpiredTimes(session.challenges, now)
	digest := sha256.Sum256([]byte(challenge))
	if _, issued := session.challenges[digest]; !issued {
		return nil, nil
	}
	delete(session.challenges, digest)
	return session, nil
}

func (a *authStore) validSession(cookieToken, clientKey string) bool {
	if !validSecretLength(clientKey) {
		return false
	}
	keyDigest := sha256.Sum256([]byte(clientKey))
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	session, ok := a.sessionLocked(cookieToken, now)
	if !ok {
		return false
	}
	if _, ok = session.requestKeys[keyDigest]; !ok {
		return false
	}
	session.requestKeys[keyDigest] = now
	a.touchLocked(session, now)
	return true
}

// revokeLocked forgets a session, on disk first when it is enrolled, and
// reports whether it is gone. A failed write leaves it in place, so the browser
// is told that it is still signed in and can retry, instead of coming back
// after a restart. A write of unknown durability is tried once more; if that
// does not settle it, the session is gone and the error still reported.
func (a *authStore) revokeLocked(cookie [32]byte, session *authSession) (bool, error) {
	var err error
	if session.publicKey != nil {
		now := a.now().UTC()
		if err = a.saveLocked(now, session); errors.Is(err, state.ErrNamesUncertain) {
			if a.saveLocked(now, session) == nil {
				err = nil
			}
		} else if err != nil {
			return false, err
		}
	}
	delete(a.sessions, cookie)
	return true, err
}

// revokeSession ends the session of cookieToken and reports whether it ended.
func (a *authStore) revokeSession(cookieToken string) (bool, error) {
	cookie := sha256.Sum256([]byte(cookieToken))
	a.mu.Lock()
	defer a.mu.Unlock()
	session, ok := a.sessions[cookie]
	if !ok {
		return false, nil
	}
	return a.revokeLocked(cookie, session)
}

// revokeSessionByKey revokes the session associated with clientKey even when a
// newer bootstrap in another tab has already overwritten the browser cookie.
func (a *authStore) revokeSessionByKey(clientKey string) (bool, error) {
	if !validSecretLength(clientKey) {
		return false, nil
	}
	keyDigest := sha256.Sum256([]byte(clientKey))
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneSessionsLocked(a.now().UTC())
	for cookie, session := range a.sessions {
		if _, ok := session.requestKeys[keyDigest]; ok {
			return a.revokeLocked(cookie, session)
		}
	}
	return false, nil
}

// revokeAll signs every browser out at once, including sign-ins under way. It
// always takes effect in memory; an error means the file may still name
// sessions that a restart would bring back, and the caller can retry. It also
// tries a file that was unusable before, which repairs the store.
func (a *authStore) revokeAll() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	clear(a.sessions)
	clear(a.bootstrapCodes)
	if a.persistence == nil {
		return nil
	}
	err := a.replaceLocked(a.now().UTC(), nil)
	if err == nil || errors.Is(err, state.ErrNamesUncertain) {
		a.unusable = false
	}
	return err
}

// parseSessionPublicKey reads an unpadded base64url uncompressed P-256 point,
// WebCrypto's "raw" export. Anything else is nil.
func parseSessionPublicKey(encoded string) *ecdsa.PublicKey {
	point, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil
	}
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		return nil
	}
	return key
}

func resumeMessage(authority, challenge string) []byte {
	return []byte(sessionResumeDomain + "\n" + authority + "\n" + challenge)
}

// validResumeSignature checks WebCrypto's fixed-length r||s ECDSA signature.
func validResumeSignature(key *ecdsa.PublicKey, authority, challenge, signature string) bool {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(signature)
	if err != nil || len(raw) != 64 {
		return false
	}
	digest := sha256.Sum256(resumeMessage(authority, challenge))
	return ecdsa.Verify(key, digest[:], new(big.Int).SetBytes(raw[:32]), new(big.Int).SetBytes(raw[32:]))
}

func randomSecretToken() (string, [32]byte, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", [32]byte{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	return token, sha256.Sum256([]byte(token)), nil
}
