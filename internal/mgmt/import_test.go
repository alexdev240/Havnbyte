package mgmt_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/mgmt"
	"github.com/alexdev240/havnbyte/internal/staging"
	"github.com/alexdev240/havnbyte/internal/transfer"
)

type googleStub struct {
	next http.RoundTripper
	hits atomic.Int32
}

// RoundTrip answers every Google request locally so the test never leaves the machine.
func (g *googleStub) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(r.URL.Hostname(), "googleapis.com") {
		return g.next.RoundTrip(r)
	}
	g.hits.Add(1)
	return &http.Response{
		StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"error":"invalid_grant"}`)), Request: r,
	}, nil
}

// An import that brings a Drive authorization must make Drive usable at once, not after a restart.
func TestImportActivatesDriveWithoutRestart(t *testing.T) {
	stub := &googleStub{next: http.DefaultTransport}
	http.DefaultTransport = stub
	defer func() { http.DefaultTransport = stub.next }()
	ctx := context.Background()

	open := func() (string, *catalog.DB, *crypto.Keyring) {
		dir := t.TempDir()
		kr, err := crypto.LoadOrCreateKeyFile(filepath.Join(dir, "master.key"))
		if err != nil {
			t.Fatal(err)
		}
		db, err := catalog.Open(filepath.Join(dir, "havnbyte.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return dir, db, kr
	}
	_, srcDB, srcKR := open()
	if err := mgmt.NewOAuthManager(srcDB, srcKR).SaveGoogleConfig(ctx, mgmt.GoogleOAuthConfig{
		ClientID: "id", ClientSecret: "not-a-secret", RefreshToken: "not-a-token",
	}); err != nil {
		t.Fatal(err)
	}
	archive, err := mgmt.ExportConfig(ctx, srcDB, srcKR, "export-password")
	if err != nil {
		t.Fatal(err)
	}

	dir, db, kr := open()
	stage, err := staging.New(staging.Options{Root: filepath.Join(dir, "cache")})
	if err != nil {
		t.Fatal(err)
	}
	auth := mgmt.NewAuthManager(db, dir, false, time.Now)
	claim, err := auth.EnsureClaimToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	eng := transfer.NewEngine(transfer.Options{DB: db, Keyring: kr, Staging: stage})
	ts := httptest.NewServer(mgmt.NewServer(mgmt.Options{DB: db, Keyring: kr, Staging: stage, Engine: eng, Auth: auth, DataDir: dir}).Handler())
	defer ts.Close()

	var cookies []*http.Cookie
	var csrf string
	post := func(path, contentType string, body []byte) (int, []byte) {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("X-CSRF-Token", csrf)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if len(resp.Cookies()) > 0 {
			cookies = resp.Cookies()
		}
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}
	creds, _ := json.Marshal(map[string]string{"claimToken": strings.TrimSpace(claim), "username": "owner", "password": "strong-password-123"})
	code, raw := post("/api/setup/claim", "application/json", creds)
	var session struct {
		CSRFToken string `json:"csrfToken"`
	}
	if err := json.Unmarshal(raw, &session); err != nil || code != http.StatusOK {
		t.Fatalf("claim: %d %s", code, raw)
	}
	csrf = session.CSRFToken

	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	_ = mw.WriteField("password", "export-password")
	part, _ := mw.CreateFormFile("file", "config.hbe")
	_, _ = part.Write(archive)
	_ = mw.Close()
	if code, raw := post("/api/import", mw.FormDataContentType(), form.Bytes()); code != http.StatusOK {
		t.Fatalf("import: %d %s", code, raw)
	}
	stub.hits.Store(0)
	post("/api/recovery/discover", "application/json", []byte(`{"dryRun":true}`))
	if stub.hits.Load() == 0 {
		t.Fatal("Drive was not contacted after the import: the engine still has no Drive connection")
	}
}
