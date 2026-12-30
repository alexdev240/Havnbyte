package mgmt_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/mgmt"
	"github.com/alexdev240/havnbyte/internal/staging"
	"github.com/alexdev240/havnbyte/internal/transfer"
	"github.com/alexdev240/havnbyte/internal/types"
)

func TestClaimAuthCSRFOIDCRedactionAndExport(t *testing.T) {
	dir := t.TempDir()
	kr, err := crypto.LoadOrCreateKeyFile(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("LoadOrCreateKeyFile: %v", err)
	}
	db, err := catalog.Open(filepath.Join(dir, "havnbyte.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	stage, err := staging.New(staging.Options{Root: filepath.Join(dir, "cache")})
	if err != nil {
		t.Fatalf("staging: %v", err)
	}
	eng := transfer.NewEngine(transfer.Options{DB: db, Keyring: kr, Staging: stage})
	now := time.Now()
	auth := mgmt.NewAuthManager(db, dir, false, func() time.Time { return now })
	claimTok, err := auth.EnsureClaimToken(context.Background())
	if err != nil || claimTok == "" {
		t.Fatalf("EnsureClaimToken: %v", err)
	}

	srv := mgmt.NewServer(mgmt.Options{DB: db, Keyring: kr, Staging: stage, Engine: eng, Auth: auth, DataDir: dir})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Unauthenticated admin access MUST be blocked.
	resp, _ := http.Get(ts.URL + "/api/overview")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated overview, got %d", resp.StatusCode)
	}

	// Wrong claim token rejected.
	badClaim, _ := json.Marshal(map[string]string{"claimToken": "wrong", "username": "owner", "password": "strong-password-123"})
	resp, _ = http.Post(ts.URL+"/api/setup/claim", "application/json", bytes.NewReader(badClaim))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 bad claim token, got %d", resp.StatusCode)
	}

	// Valid claim succeeds and sets cookie + returns CSRF token.
	goodClaim, _ := json.Marshal(map[string]string{"claimToken": strings.TrimSpace(claimTok), "username": "owner", "password": "strong-password-123"})
	resp, err = http.Post(ts.URL+"/api/setup/claim", "application/json", bytes.NewReader(goodClaim))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("valid claim failed: status=%v err=%v", resp.StatusCode, err)
	}
	cookies := resp.Cookies()
	var claimOut struct {
		CSRFToken string `json:"csrfToken"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&claimOut)
	_ = resp.Body.Close()

	// Re-claim MUST fail (single owner only).
	resp, _ = http.Post(ts.URL+"/api/setup/claim", "application/json", bytes.NewReader(goodClaim))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on second claim, got %d", resp.StatusCode)
	}

	// CSRF missing on state-changing request MUST fail with 403.
	bktBody, _ := json.Marshal(map[string]string{"name": "amp", "ackMode": "remote"})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/buckets", bytes.NewReader(bktBody))
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, _ = http.DefaultClient.Do(req)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 missing CSRF, got %d", resp.StatusCode)
	}

	// With CSRF token, creating bucket succeeds.
	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/buckets", bytes.NewReader(bktBody))
	req2.Header.Set("X-CSRF-Token", claimOut.CSRFToken)
	for _, c := range cookies {
		req2.AddCookie(c)
	}
	resp, _ = http.DefaultClient.Do(req2)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 create bucket with CSRF, got %d", resp.StatusCode)
	}

	// Pocket ID OIDC strict subject binding.
	ctx := context.Background()
	var userID string
	_ = db.SQL().QueryRowContext(ctx, "SELECT id FROM users LIMIT 1;").Scan(&userID)
	_ = auth.BindOIDC(ctx, userID, "https://id.home.example", "sub-owner-1")
	if _, err := auth.LoginOIDC(ctx, "https://id.home.example", "sub-attacker", "127.0.0.1:1", "ua"); err == nil {
		t.Fatal("expected OIDC subject mismatch denial")
	}
	if _, err := auth.LoginOIDC(ctx, "https://id.home.example", "sub-owner-1", "127.0.0.1:1", "ua"); err != nil {
		t.Fatalf("expected bound OIDC subject to succeed: %v", err)
	}

	// Access key create, rotate, revoke.
	bkt, _ := db.GetBucketByName(ctx, "amp")
	k1, _, err := db.CreateAccessKey(ctx, kr, "amp-prod", []types.BucketGrant{{BucketID: bkt.ID, CanRead: true, CanWrite: true}}, "")
	if err != nil {
		t.Fatalf("CreateAccessKey: %v", err)
	}
	if err := db.RevokeAccessKey(ctx, k1.ID); err != nil {
		t.Fatalf("RevokeAccessKey: %v", err)
	}
	if _, _, ok := db.LookupAccessKeySecret(ctx, kr, k1.AccessKeyID); ok {
		t.Fatal("revoked key must not authenticate")
	}

	// Encrypted export & invalid password rejection without corrupting DB.
	archive, err := mgmt.ExportConfig(ctx, db, kr, "export-secret-pw")
	if err != nil {
		t.Fatalf("ExportConfig: %v", err)
	}
	if _, err := mgmt.ImportConfig(ctx, db, kr, "wrong-pw", archive); err == nil {
		t.Fatal("expected invalid password error on import")
	}
	if bkts, _ := db.ListBuckets(ctx); len(bkts) != 1 {
		t.Fatalf("failed import altered live DB: %+v", bkts)
	}

	// TLS Local CA + SAN leaf generation & inspection.
	certPath, _, _, err := mgmt.GenerateLocalCAAndLeaf(filepath.Join(dir, "tls"), []string{"havnbyte.home.example"}, []string{"192.168.1.50"})
	if err != nil {
		t.Fatalf("GenerateLocalCAAndLeaf: %v", err)
	}
	dns, ips, _, days, err := mgmt.InspectCert(certPath)
	if err != nil || len(dns) != 1 || len(ips) != 1 || days < 365 {
		t.Fatalf("InspectCert unexpected: dns=%v ips=%v days=%d err=%v", dns, ips, days, err)
	}

	// Redirect URI LAN validator checks.
	if _, valid := mgmt.ValidateLANRedirectURI("https://192.168.1.50:8080/api/auth/google/callback"); valid {
		t.Fatal("raw LAN IP must be rejected for Google OAuth")
	}
	if _, valid := mgmt.ValidateLANRedirectURI("https://havnbyte.local:8080/api/auth/google/callback"); valid {
		t.Fatal(".local must be rejected for Google OAuth")
	}
	if warns, valid := mgmt.ValidateLANRedirectURI("https://havnbyte.home.example:8080/api/auth/google/callback"); !valid || len(warns) == 0 {
		t.Fatalf("owned domain should be valid with testing-mode warning: valid=%v warns=%v", valid, warns)
	}

	// Secret redaction check.
	redacted := mgmt.RedactString("Authorization: Bearer secret123 https://discord.com/api/webhooks/123/abc?access_token=xyz")
	if strings.Contains(redacted, "secret123") || strings.Contains(redacted, "abc") || strings.Contains(redacted, "xyz") {
		t.Fatalf("redaction leaked secret: %q", redacted)
	}

	// Session expiry check.
	now = now.Add(8 * 24 * time.Hour)
	req3, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/overview", nil)
	for _, c := range cookies {
		req3.AddCookie(c)
	}
	resp, _ = http.DefaultClient.Do(req3)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after session expiry, got %d", resp.StatusCode)
	}
}
