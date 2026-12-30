package mgmt

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/crypto"
)

const (
	sessionCookieName = "hb_session"
	csrfHeaderName    = "X-CSRF-Token"
	sessionIdleTTL    = 24 * time.Hour
	sessionAbsTTL     = 7 * 24 * time.Hour
	claimTTL          = 24 * time.Hour
)

// Session represents an authenticated owner session.
type Session struct {
	ID         string
	UserID     string
	Username   string
	CSRFToken  string
	CreatedAt  int64
	ExpiresAt  int64
	LastSeenAt int64
}

// AuthManager handles first-run claim tokens, local password login, hardened sessions,
// CSRF enforcement, and per-IP login rate limiting.
type AuthManager struct {
	db            *catalog.DB
	dataDir       string
	secureCookies bool
	nowFn         func() time.Time

	rateMu   sync.Mutex
	attempts map[string][]time.Time
}

func NewAuthManager(db *catalog.DB, dataDir string, secureCookies bool, nowFn func() time.Time) *AuthManager {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &AuthManager{
		db:            db,
		dataDir:       dataDir,
		secureCookies: secureCookies,
		nowFn:         nowFn,
		attempts:      make(map[string][]time.Time),
	}
}

func (a *AuthManager) SetSecureCookies(v bool) { a.secureCookies = v }

// HasOwner reports whether the single local administrator account exists.
func (a *AuthManager) HasOwner(ctx context.Context) (bool, error) {
	var count int
	if err := a.db.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM users;").Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

// EnsureClaimToken creates a fresh one-time installer claim token if no owner exists
// and writes it to <dataDir>/claim.token (0600 permissions). Returns plaintext token only when newly created.
func (a *AuthManager) EnsureClaimToken(ctx context.Context) (string, error) {
	hasOwner, err := a.HasOwner(ctx)
	if err != nil || hasOwner {
		return "", err
	}
	now := a.nowFn().Unix()
	var activeCount int
	_ = a.db.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM claim_tokens WHERE used_at IS NULL AND expires_at > ?;", now).Scan(&activeCount)
	if activeCount > 0 {
		// Re-read existing token file if present (never logs hash).
		if raw, err := os.ReadFile(filepath.Join(a.dataDir, "claim.token")); err == nil {
			return string(raw), nil
		}
		return "", nil
	}

	token, err := crypto.RandomToken(24)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(token))
	idRand, _ := crypto.RandomHex(8)
	if _, err := a.db.SQL().ExecContext(ctx, `
		INSERT INTO claim_tokens (id, token_hash, expires_at, created_at) VALUES (?, ?, ?, ?);
	`, "clm_"+idRand, hex.EncodeToString(sum[:]), now+int64(claimTTL.Seconds()), now); err != nil {
		return "", err
	}
	if a.dataDir != "" {
		_ = os.MkdirAll(a.dataDir, 0o700)
		_ = os.WriteFile(filepath.Join(a.dataDir, "claim.token"), []byte(token+"\n"), 0o600)
	}
	return token, nil
}

// ClaimOwner verifies the one-time claim token and creates the single local admin account.
func (a *AuthManager) ClaimOwner(ctx context.Context, claimToken, username, password string) (*Session, error) {
	hasOwner, err := a.HasOwner(ctx)
	if err != nil {
		return nil, err
	}
	if hasOwner {
		return nil, errors.New("instance already claimed")
	}
	if len(username) < 2 || len(password) < 10 {
		return nil, errors.New("username (>=2 chars) and password (>=10 chars) required")
	}

	now := a.nowFn().Unix()
	sum := sha256.Sum256([]byte(claimToken))
	wantHash := hex.EncodeToString(sum[:])

	var tokenID, storedHash string
	var expiresAt int64
	err = a.db.SQL().QueryRowContext(ctx, `
		SELECT id, token_hash, expires_at FROM claim_tokens WHERE used_at IS NULL ORDER BY created_at DESC LIMIT 1;
	`).Scan(&tokenID, &storedHash, &expiresAt)
	if err != nil {
		return nil, errors.New("invalid or missing claim token")
	}
	if now > expiresAt {
		return nil, errors.New("claim token expired; restart service to issue a new token")
	}
	if subtle.ConstantTimeCompare([]byte(wantHash), []byte(storedHash)) != 1 {
		return nil, errors.New("invalid claim token")
	}

	hash, err := crypto.HashPassword(password)
	if err != nil {
		return nil, err
	}
	uRand, _ := crypto.RandomHex(8)
	userID := "usr_" + uRand

	tx, err := a.db.SQL().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	var ownerCount int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users;").Scan(&ownerCount); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	if ownerCount > 0 {
		_ = tx.Rollback()
		return nil, errors.New("instance already claimed")
	}
	res, err := tx.ExecContext(ctx, "UPDATE claim_tokens SET used_at = ? WHERE id = ? AND used_at IS NULL;", now, tokenID)
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		_ = tx.Rollback()
		return nil, errors.New("claim token already used")
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO users (id, username, password_hash, disabled, created_at, updated_at)
		VALUES (?, ?, ?, 0, ?, ?);
	`, userID, username, hash, now, now); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if a.dataDir != "" {
		_ = os.Remove(filepath.Join(a.dataDir, "claim.token"))
	}
	a.db.RecordAudit(ctx, "owner", userID, "setup.claim", "user", username, "ok", nil)
	return a.CreateSession(ctx, userID, username, "", "")
}

// Login verifies username/password with per-IP rate limiting.
func (a *AuthManager) Login(ctx context.Context, username, password, remoteAddr, ua string) (*Session, error) {
	ip := clientIP(remoteAddr)
	if !a.allowAttempt(ip) {
		return nil, errors.New("too many login attempts; wait a minute before retrying")
	}
	var id, hash string
	var disabled int
	err := a.db.SQL().QueryRowContext(ctx, `
		SELECT id, password_hash, disabled FROM users WHERE username = ?;
	`, username).Scan(&id, &hash, &disabled)
	if errors.Is(err, sql.ErrNoRows) {
		// Burn an Argon2id verify to avoid leaking whether a username exists via response timing.
		_, _ = crypto.VerifyPassword(password, "$argon2id$v=19$m=65536,t=2,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
		a.recordFailure(ip)
		a.db.RecordAudit(ctx, "anonymous", ip, "auth.login", "user", username, "denied", nil)
		return nil, errors.New("invalid username or password")
	}
	if err != nil {
		return nil, err
	}
	if disabled != 0 {
		return nil, errors.New("account disabled")
	}
	ok, err := crypto.VerifyPassword(password, hash)
	if err != nil || !ok {
		a.recordFailure(ip)
		a.db.RecordAudit(ctx, "anonymous", ip, "auth.login", "user", username, "denied", nil)
		return nil, errors.New("invalid username or password")
	}
	a.db.RecordAudit(ctx, "owner", id, "auth.login", "user", username, "ok", nil)
	return a.CreateSession(ctx, id, username, remoteAddr, ua)
}

// CreateSession inserts a new hardened session record.
func (a *AuthManager) CreateSession(ctx context.Context, userID, username, remoteAddr, ua string) (*Session, error) {
	sid, err := crypto.RandomToken(32)
	if err != nil {
		return nil, err
	}
	csrf, err := crypto.RandomToken(24)
	if err != nil {
		return nil, err
	}
	now := a.nowFn().Unix()
	exp := now + int64(sessionAbsTTL.Seconds())
	if _, err := a.db.SQL().ExecContext(ctx, `
		INSERT INTO sessions (id, user_id, csrf_token, created_at, expires_at, last_seen_at, user_agent, remote_addr)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?);
	`, sid, userID, csrf, now, exp, now, truncate(ua, 200), clientIP(remoteAddr)); err != nil {
		return nil, err
	}
	return &Session{
		ID: sid, UserID: userID, Username: username, CSRFToken: csrf,
		CreatedAt: now, ExpiresAt: exp, LastSeenAt: now,
	}, nil
}

// ValidateRequest resolves a valid session from the session cookie (checking idle & absolute expiry).
func (a *AuthManager) ValidateRequest(r *http.Request) (*Session, error) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return nil, errors.New("unauthenticated")
	}
	now := a.nowFn().Unix()
	var s Session
	var disabled int
	err = a.db.SQL().QueryRowContext(r.Context(), `
		SELECT s.id, s.user_id, u.username, s.csrf_token, s.created_at, s.expires_at, s.last_seen_at, u.disabled
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.id = ?;
	`, c.Value).Scan(&s.ID, &s.UserID, &s.Username, &s.CSRFToken, &s.CreatedAt, &s.ExpiresAt, &s.LastSeenAt, &disabled)
	if err != nil {
		return nil, errors.New("invalid session")
	}
	if disabled != 0 {
		_ = a.DeleteSession(r.Context(), s.ID)
		return nil, errors.New("account disabled")
	}
	if now > s.ExpiresAt || now-s.LastSeenAt > int64(sessionIdleTTL.Seconds()) {
		_ = a.DeleteSession(r.Context(), s.ID)
		return nil, errors.New("session expired")
	}
	_, _ = a.db.SQL().ExecContext(r.Context(), "UPDATE sessions SET last_seen_at = ? WHERE id = ?;", now, s.ID)
	return &s, nil
}

// VerifyCSRF validates X-CSRF-Token on state-changing requests.
func (a *AuthManager) VerifyCSRF(r *http.Request, s *Session) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
		return true
	}
	got := r.Header.Get(csrfHeaderName)
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.CSRFToken)) == 1
}

// DeleteSession invalidates a session.
func (a *AuthManager) DeleteSession(ctx context.Context, sid string) error {
	_, err := a.db.SQL().ExecContext(ctx, "DELETE FROM sessions WHERE id = ?;", sid)
	return err
}

// SetSessionCookie writes the hardened session cookie.
func (a *AuthManager) SetSessionCookie(w http.ResponseWriter, r *http.Request, s *Session) {
	secure := a.secureCookies || r.TLS != nil
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    s.ID,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
		MaxAge:   int(sessionAbsTTL.Seconds()),
	})
}

// ClearSessionCookie clears the session cookie.
func (a *AuthManager) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   a.secureCookies,
		MaxAge:   -1,
	})
}

// BindOIDC binds exactly one approved Pocket ID issuer and subject to the single owner account.
func (a *AuthManager) BindOIDC(ctx context.Context, userID, issuer, subject string) error {
	_, err := a.db.SQL().ExecContext(ctx, `
		UPDATE users SET oidc_issuer = ?, oidc_subject = ?, updated_at = ? WHERE id = ?;
	`, issuer, subject, a.nowFn().Unix(), userID)
	return err
}

// LoginOIDC verifies issuer+subject match the single bound owner account.
// Returns distinct error strings for mismatch vs disabled account.
func (a *AuthManager) LoginOIDC(ctx context.Context, issuer, subject, remoteAddr, ua string) (*Session, error) {
	var id, username, boundIssuer, boundSub string
	var disabled int
	err := a.db.SQL().QueryRowContext(ctx, `
		SELECT id, username, oidc_issuer, oidc_subject, disabled FROM users LIMIT 1;
	`).Scan(&id, &username, &boundIssuer, &boundSub, &disabled)
	if err != nil {
		return nil, errors.New("owner account not configured")
	}
	if disabled != 0 {
		return nil, errors.New("account disabled")
	}
	if boundIssuer == "" || boundSub == "" {
		return nil, errors.New("OIDC identity is not bound to this owner account")
	}
	if boundIssuer != issuer || subtle.ConstantTimeCompare([]byte(boundSub), []byte(subject)) != 1 {
		a.db.RecordAudit(ctx, "oidc", issuer, "auth.oidc.login", "user", username, "denied_mismatch", nil)
		return nil, errors.New("OIDC identity mismatch: this account is bound to a different subject")
	}
	a.db.RecordAudit(ctx, "owner", id, "auth.oidc.login", "user", username, "ok", nil)
	return a.CreateSession(ctx, id, username, remoteAddr, ua)
}

// ResetLocalPassword resets the single owner's local password (used only by CLI recovery).
func (a *AuthManager) ResetLocalPassword(ctx context.Context, newPassword string) error {
	if len(newPassword) < 10 {
		return errors.New("password must be at least 10 characters")
	}
	hash, err := crypto.HashPassword(newPassword)
	if err != nil {
		return err
	}
	res, err := a.db.SQL().ExecContext(ctx, "UPDATE users SET password_hash = ?, disabled = 0, updated_at = ?;", hash, a.nowFn().Unix())
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return errors.New("no owner account exists")
	}
	_, _ = a.db.SQL().ExecContext(ctx, "DELETE FROM sessions;")
	return nil
}

func (a *AuthManager) allowAttempt(ip string) bool {
	a.rateMu.Lock()
	defer a.rateMu.Unlock()
	cutoff := a.nowFn().Add(-1 * time.Minute)
	// Evict stale IP entries to keep the map bounded over years of uptime.
	if len(a.attempts) > 512 {
		for k, ts := range a.attempts {
			var kept []time.Time
			for _, t := range ts {
				if t.After(cutoff) {
					kept = append(kept, t)
				}
			}
			if len(kept) == 0 {
				delete(a.attempts, k)
			} else {
				a.attempts[k] = kept
			}
		}
	}
	var kept []time.Time
	for _, t := range a.attempts[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(a.attempts, ip)
	} else {
		a.attempts[ip] = kept
	}
	return len(kept) < 10
}

func (a *AuthManager) recordFailure(ip string) {
	a.rateMu.Lock()
	defer a.rateMu.Unlock()
	a.attempts[ip] = append(a.attempts[ip], a.nowFn())
}

func clientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

// RequireOwner enforces owner session + CSRF for protected API endpoints.
func (a *AuthManager) RequireOwner(next func(http.ResponseWriter, *http.Request, *Session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s, err := a.ValidateRequest(r)
		if err != nil {
			writeAPIError(w, http.StatusUnauthorized, "unauthorized", err.Error())
			return
		}
		if !a.VerifyCSRF(r, s) {
			writeAPIError(w, http.StatusForbidden, "csrf_invalid", "Missing or invalid CSRF token")
			return
		}
		next(w, r, s)
	}
}

// FormatSetupClaimHint produces a clean startup banner message (never logged to audit/HTTP).
func FormatSetupClaimHint(mgmtURL, token string) string {
	return fmt.Sprintf("First-time setup ready at %s — one-time claim token: %s (expires in 24h)", mgmtURL, token)
}
