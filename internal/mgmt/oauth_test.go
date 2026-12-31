package mgmt_test

import (
	"context"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/mgmt"
)

func TestGoogleRedirectURIRules(t *testing.T) {
	const cb = "/api/auth/google/callback"
	cases := []struct {
		name, uri string
		valid     bool
		wantText  string // expected in the first message
	}{
		{"proxy hostname on 443", "https://backup.example.com" + cb, true, "Testing mode"},
		{"split DNS hostname with port", "https://havnbyte.home.example:8080" + cb, true, "Testing mode"},
		{"proxy with path prefix", "https://example.com/havnbyte" + cb, true, "Testing mode"},
		{"localhost over http", "http://localhost:8080" + cb, true, "port forward"},
		{"localhost over https", "https://localhost:8080" + cb, true, "port forward"},
		{"uppercase localhost", "http://LOCALHOST:8080" + cb, true, "port forward"},
		{"IPv4 loopback", "http://127.0.0.1:8080" + cb, true, "port forward"},
		{"IPv6 loopback", "http://[::1]:8080" + cb, true, "port forward"},

		{"LAN IP over http", "http://192.168.1.50:8080" + cb, false, "port forward"},
		{"LAN IP over https", "https://10.0.0.5" + cb, false, "raw LAN IP"},
		{"IPv6 unique local", "https://[fd00::5]:8080" + cb, false, "raw LAN IP"},
		{"mDNS hostname", "https://havnbyte.local:8080" + cb, false, "private hostnames"},
		{"mDNS trailing dot", "https://havnbyte.local." + cb, false, "private hostnames"},
		{"router hostname", "https://havnbyte.lan" + cb, false, "private hostnames"},
		{"single-word hostname", "https://havnbyte:8080" + cb, false, "private hostnames"},
		{"http on public hostname", "http://backup.example.com" + cb, false, "requires HTTPS"},
		{"localhost lookalike", "http://localhost.example.com" + cb, false, "requires HTTPS"},
		{"wrong path", "https://backup.example.com/api/auth/oidc/callback", false, cb},
		{"trailing slash", "https://backup.example.com" + cb + "/", false, cb},
		{"credentials", "https://user:pw@backup.example.com" + cb, false, "username"},
		{"fragment", "https://backup.example.com" + cb + "#x", false, "fragment"},
		{"missing host", "https://:8080" + cb, false, "valid http(s) URL"},
		{"not a URL", "backup.example.com", false, "valid http(s) URL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msgs, valid := mgmt.ValidateLANRedirectURI(tc.uri)
			if valid != tc.valid {
				t.Fatalf("valid=%v, want %v (messages %v)", valid, tc.valid, msgs)
			}
			if len(msgs) == 0 || !strings.Contains(msgs[0], tc.wantText) {
				t.Fatalf("first message should contain %q, got %v", tc.wantText, msgs)
			}
		})
	}
}

func TestStartGoogleAuthChecksSavedCallback(t *testing.T) {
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
	ctx := context.Background()
	m := mgmt.NewOAuthManager(db, kr)

	// SaveGoogleConfig does not validate, so this stands in for an older or imported configuration.
	save := func(uri string) {
		t.Helper()
		if err := m.SaveGoogleConfig(ctx, mgmt.GoogleOAuthConfig{ClientID: "test-client", RedirectURI: uri}); err != nil {
			t.Fatalf("SaveGoogleConfig: %v", err)
		}
	}

	save("http://192.168.1.50:8080/api/auth/google/callback")
	if authURL, err := m.StartGoogleAuth(ctx); err == nil || authURL != "" {
		t.Fatalf("LAN IP callback must stop before Google: url=%q err=%v", authURL, err)
	}

	for _, uri := range []string{
		"https://backup.example.com/api/auth/google/callback",
		"http://localhost:8080/api/auth/google/callback",
	} {
		save(uri)
		authURL, err := m.StartGoogleAuth(ctx)
		if err != nil {
			t.Fatalf("StartGoogleAuth(%s): %v", uri, err)
		}
		u, err := url.Parse(authURL)
		if err != nil {
			t.Fatalf("parse auth URL: %v", err)
		}
		if got := u.Query().Get("redirect_uri"); got != uri {
			t.Fatalf("redirect_uri=%q, want exact saved callback %q", got, uri)
		}
	}
}
