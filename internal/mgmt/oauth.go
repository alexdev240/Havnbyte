package mgmt

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/drive"
)

// GoogleOAuthConfig holds the owner-supplied personal Google OAuth client configuration.
// Secrets are encrypted at rest with the machine-local keyring.
type GoogleOAuthConfig struct {
	ClientID       string `json:"clientId"`
	ClientSecret   string `json:"clientSecret,omitempty"`
	RedirectURI    string `json:"redirectUri"`
	RefreshToken   string `json:"refreshToken,omitempty"`
	ConnectedEmail string `json:"connectedEmail,omitempty"`
	TestingMode    bool   `json:"testingMode"`
	ConnectedAt    *int64 `json:"connectedAt,omitempty"`
}

// OIDCConfig holds optional Pocket ID OpenID Connect configuration.
type OIDCConfig struct {
	Enabled      bool   `json:"enabled"`
	Issuer       string `json:"issuer"`
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret,omitempty"`
	RedirectURI  string `json:"redirectUri"`
	BoundSubject string `json:"boundSubject,omitempty"`
	DisplayName  string `json:"displayName,omitempty"`
}

type pendingOAuth struct {
	state     string
	nonce     string
	verifier  string
	expiresAt time.Time
}

// OAuthManager manages Google OAuth (strictly drive.file) and Pocket ID OIDC flows.
type OAuthManager struct {
	db *catalog.DB
	kr *crypto.Keyring

	mu             sync.Mutex
	googlePending  map[string]pendingOAuth
	oidcPending    map[string]pendingOAuth
	cachedToken    string
	cachedExpiry   time.Time
	googleEndpoint oauth2.Endpoint
}

func NewOAuthManager(db *catalog.DB, kr *crypto.Keyring) *OAuthManager {
	return &OAuthManager{
		db:            db,
		kr:            kr,
		googlePending: make(map[string]pendingOAuth),
		oidcPending:   make(map[string]pendingOAuth),
		googleEndpoint: oauth2.Endpoint{
			AuthURL:  "https://accounts.google.com/o/oauth2/v2/auth",
			TokenURL: "https://oauth2.googleapis.com/token",
		},
	}
}

// googleCallbackPath is the route registered in Server.Handler for Google's OAuth response.
const googleCallbackPath = "/api/auth/google/callback"

// isPrivateOnlyHostname reports hostnames without a public top-level domain, which Google
// refuses to register. The suffix list covers common home-network names and is not exhaustive.
func isPrivateOnlyHostname(host string) bool {
	if !strings.Contains(host, ".") {
		return true
	}
	for _, suffix := range []string{".local", ".localdomain", ".localhost", ".lan", ".home", ".internal", ".intranet", ".private", ".corp"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// ValidateLANRedirectURI inspects a redirect URI against Google OAuth Web App constraints
// and returns human-readable warnings/errors. When valid is false, warnings[0] is the reason.
func ValidateLANRedirectURI(rawURI string) (warnings []string, valid bool) {
	u, err := url.Parse(strings.TrimSpace(rawURI))
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return []string{"Redirect URI must be a valid http(s) URL."}, false
	}
	if u.User != nil || u.Fragment != "" {
		return []string{"Redirect URI must not contain a username, password or # fragment."}, false
	}
	if !strings.HasSuffix(u.Path, googleCallbackPath) {
		return []string{"Redirect URI must end with " + googleCallbackPath + ", the address where Havnbyte receives Google's response."}, false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	ip := net.ParseIP(host)
	if ip != nil && !ip.IsLoopback() {
		return []string{"Google OAuth Web clients reject raw LAN IP addresses (" + host + "). Use a registered HTTPS hostname under a domain you own with local DNS pointing to this container, or localhost through an SSH port forward."}, false
	}
	if host == "localhost" || ip != nil {
		warnings = append(warnings, "A localhost redirect points to the browser computer, not the LXC host. It only works from the same machine or through an SSH local port forward.")
	} else {
		if isPrivateOnlyHostname(host) {
			return []string{"Google OAuth rejects private hostnames (" + host + "), including .local and single-word names. Use a registered hostname under a domain you own, or localhost through an SSH port forward."}, false
		}
		if u.Scheme != "https" {
			return []string{"Google OAuth requires HTTPS for every callback except localhost. Use https:// with a trusted certificate."}, false
		}
	}
	warnings = append(warnings, "If your Google OAuth app stays in Testing mode, refresh tokens expire after 7 days. Publish to 'In production' for your own account for long-lived offline access.")
	return warnings, true
}

func (m *OAuthManager) SaveGoogleConfig(ctx context.Context, cfg GoogleOAuthConfig) error {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	enc, err := m.kr.Seal(raw, []byte("setting:google_oauth"))
	if err != nil {
		return err
	}
	b64, _ := json.Marshal(base64.StdEncoding.EncodeToString(enc))
	return m.db.SetSetting(ctx, "google_oauth_enc", string(b64))
}

func (m *OAuthManager) LoadGoogleConfig(ctx context.Context) (*GoogleOAuthConfig, error) {
	val, ok, err := m.db.GetSetting(ctx, "google_oauth_enc")
	if err != nil || !ok {
		return &GoogleOAuthConfig{}, err
	}
	var b64 string
	if err := json.Unmarshal([]byte(val), &b64); err != nil {
		return nil, err
	}
	enc, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, err
	}
	plain, err := m.kr.Open(enc, []byte("setting:google_oauth"))
	if err != nil {
		return nil, err
	}
	var cfg GoogleOAuthConfig
	if err := json.Unmarshal(plain, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// StartGoogleAuth builds the Google OAuth consent URL with strictly drive.file scope, state, and PKCE.
func (m *OAuthManager) StartGoogleAuth(ctx context.Context) (string, error) {
	cfg, err := m.LoadGoogleConfig(ctx)
	if err != nil || cfg.ClientID == "" || cfg.RedirectURI == "" {
		return "", errors.New("configure Google OAuth Client ID and Redirect URI first")
	}
	// Configurations saved or imported before stricter validation must not reach Google's error page.
	if problems, valid := ValidateLANRedirectURI(cfg.RedirectURI); !valid {
		return "", errors.New(problems[0])
	}
	state, verifier := newPKCE()
	now := time.Now()
	m.mu.Lock()
	sweepPending(m.googlePending, now)
	m.googlePending[state] = pendingOAuth{state: state, verifier: verifier, expiresAt: now.Add(15 * time.Minute)}
	m.mu.Unlock()

	oc := &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		RedirectURL:  cfg.RedirectURI,
		Scopes:       []string{drive.DriveFileScope},
		Endpoint:     m.googleEndpoint,
	}
	return oc.AuthCodeURL(state,
		oauth2.AccessTypeOffline,
		oauth2.SetAuthURLParam("prompt", "consent"),
		oauth2.SetAuthURLParam("code_challenge", pkceChallenge(verifier)),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	), nil
}

// CompleteGoogleAuth exchanges the authorization code and stores the refresh token encrypted at rest.
func (m *OAuthManager) CompleteGoogleAuth(ctx context.Context, state, code string) (*GoogleOAuthConfig, error) {
	m.mu.Lock()
	pending, ok := m.googlePending[state]
	delete(m.googlePending, state)
	m.mu.Unlock()
	if !ok || time.Now().After(pending.expiresAt) {
		return nil, errors.New("invalid or expired OAuth state")
	}
	cfg, err := m.LoadGoogleConfig(ctx)
	if err != nil || cfg.ClientID == "" {
		return nil, errors.New("Google OAuth client not configured")
	}
	oc := &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		RedirectURL:  cfg.RedirectURI,
		Scopes:       []string{drive.DriveFileScope},
		Endpoint:     m.googleEndpoint,
	}
	tok, err := oc.Exchange(ctx, code, oauth2.SetAuthURLParam("code_verifier", pending.verifier))
	if err != nil {
		return nil, fmt.Errorf("OAuth token exchange failed: %w", err)
	}
	if tok.RefreshToken != "" {
		cfg.RefreshToken = tok.RefreshToken
	}
	now := time.Now().Unix()
	cfg.ConnectedAt = &now
	if err := m.SaveGoogleConfig(ctx, *cfg); err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.cachedToken = tok.AccessToken
	m.cachedExpiry = tok.Expiry
	m.mu.Unlock()
	return cfg, nil
}

// forgetAccessToken drops the cached access token after the stored authorization was replaced.
func (m *OAuthManager) forgetAccessToken() {
	m.mu.Lock()
	m.cachedToken, m.cachedExpiry = "", time.Time{}
	m.mu.Unlock()
}

// TokenProvider returns a fresh Google OAuth access token for Drive API requests.
func (m *OAuthManager) TokenProvider(ctx context.Context) (string, error) {
	m.mu.Lock()
	if m.cachedToken != "" && time.Now().Add(2*time.Minute).Before(m.cachedExpiry) {
		tok := m.cachedToken
		m.mu.Unlock()
		return tok, nil
	}
	m.mu.Unlock()

	cfg, err := m.LoadGoogleConfig(ctx)
	if err != nil || cfg.ClientID == "" || cfg.RefreshToken == "" {
		return "", errors.New("Google Drive not authorized")
	}
	oc := &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		RedirectURL:  cfg.RedirectURI,
		Scopes:       []string{drive.DriveFileScope},
		Endpoint:     m.googleEndpoint,
	}
	ts := oc.TokenSource(ctx, &oauth2.Token{RefreshToken: cfg.RefreshToken})
	tok, err := ts.Token()
	if err != nil {
		return "", fmt.Errorf("refresh Google access token: %w", err)
	}
	m.mu.Lock()
	m.cachedToken = tok.AccessToken
	m.cachedExpiry = tok.Expiry
	m.mu.Unlock()
	return tok.AccessToken, nil
}

// Pocket ID OIDC configuration storage & flow.
func (m *OAuthManager) SaveOIDCConfig(ctx context.Context, cfg OIDCConfig) error {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	enc, err := m.kr.Seal(raw, []byte("setting:oidc"))
	if err != nil {
		return err
	}
	b64, _ := json.Marshal(base64.StdEncoding.EncodeToString(enc))
	return m.db.SetSetting(ctx, "oidc_enc", string(b64))
}

func (m *OAuthManager) LoadOIDCConfig(ctx context.Context) (*OIDCConfig, error) {
	val, ok, err := m.db.GetSetting(ctx, "oidc_enc")
	if err != nil || !ok {
		return &OIDCConfig{}, err
	}
	var b64 string
	if err := json.Unmarshal([]byte(val), &b64); err != nil {
		return nil, err
	}
	enc, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, err
	}
	plain, err := m.kr.Open(enc, []byte("setting:oidc"))
	if err != nil {
		return nil, err
	}
	var cfg OIDCConfig
	if err := json.Unmarshal(plain, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (m *OAuthManager) StartOIDCLogin(ctx context.Context) (string, error) {
	cfg, err := m.LoadOIDCConfig(ctx)
	if err != nil || !cfg.Enabled || cfg.Issuer == "" || cfg.ClientID == "" {
		return "", errors.New("Pocket ID OIDC is not configured")
	}
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return "", fmt.Errorf("identity provider unreachable: %w", err)
	}
	state, verifier := newPKCE()
	nonce, _ := crypto.RandomToken(16)
	now := time.Now()
	m.mu.Lock()
	sweepPending(m.oidcPending, now)
	m.oidcPending[state] = pendingOAuth{state: state, nonce: nonce, verifier: verifier, expiresAt: now.Add(10 * time.Minute)}
	m.mu.Unlock()

	oc := &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		RedirectURL:  cfg.RedirectURI,
		Endpoint:     provider.Endpoint(),
		Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
	}
	return oc.AuthCodeURL(state,
		oidc.Nonce(nonce),
		oauth2.SetAuthURLParam("code_challenge", pkceChallenge(verifier)),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	), nil
}

// CompleteOIDCLogin verifies the ID token signature, issuer, audience, nonce, and returns (issuer, subject).
func (m *OAuthManager) CompleteOIDCLogin(ctx context.Context, state, code string) (issuer, subject string, err error) {
	m.mu.Lock()
	pending, ok := m.oidcPending[state]
	delete(m.oidcPending, state)
	m.mu.Unlock()
	if !ok || time.Now().After(pending.expiresAt) {
		return "", "", errors.New("invalid or expired OIDC state")
	}
	cfg, err := m.LoadOIDCConfig(ctx)
	if err != nil || !cfg.Enabled {
		return "", "", errors.New("OIDC is disabled")
	}
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return "", "", fmt.Errorf("identity provider unreachable: %w", err)
	}
	oc := &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		RedirectURL:  cfg.RedirectURI,
		Endpoint:     provider.Endpoint(),
		Scopes:       []string{oidc.ScopeOpenID},
	}
	tok, err := oc.Exchange(ctx, code, oauth2.SetAuthURLParam("code_verifier", pending.verifier))
	if err != nil {
		return "", "", fmt.Errorf("identity provider token exchange failed: %w", err)
	}
	rawID, ok := tok.Extra("id_token").(string)
	if !ok || rawID == "" {
		return "", "", errors.New("identity provider did not return an id_token")
	}
	verifier := provider.Verifier(&oidc.Config{ClientID: cfg.ClientID})
	idToken, err := verifier.Verify(ctx, rawID)
	if err != nil {
		return "", "", fmt.Errorf("invalid id_token: %w", err)
	}
	if idToken.Nonce != pending.nonce {
		return "", "", errors.New("OIDC nonce mismatch")
	}
	return idToken.Issuer, idToken.Subject, nil
}

func sweepPending(m map[string]pendingOAuth, now time.Time) {
	for k, v := range m {
		if now.After(v.expiresAt) {
			delete(m, k)
		}
	}
	// Hard cap to prevent unbounded memory growth under flood.
	if len(m) > 256 {
		for k := range m {
			delete(m, k)
			if len(m) <= 128 {
				break
			}
		}
	}
}

func newPKCE() (state, verifier string) {
	sb := make([]byte, 18)
	_, _ = rand.Read(sb)
	state = base64.RawURLEncoding.EncodeToString(sb)
	vb := make([]byte, 32)
	_, _ = rand.Read(vb)
	verifier = base64.RawURLEncoding.EncodeToString(vb)
	return state, verifier
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func writeAPIError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": RedactString(msg)})
}

func writeAPIJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
