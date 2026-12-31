package mgmt_test

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/alexdev240/havnbyte/internal/catalog"
	"github.com/alexdev240/havnbyte/internal/crypto"
	"github.com/alexdev240/havnbyte/internal/mgmt"
)

func TestSetupStatusAdvertisesReachableS3Endpoint(t *testing.T) {
	dir := t.TempDir()
	kr, err := crypto.LoadOrCreateKeyFile(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := catalog.Open(filepath.Join(dir, "havnbyte.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	auth := mgmt.NewAuthManager(db, dir, false, time.Now)

	for _, tc := range []struct{ configured, host, want string }{
		{"http://localhost:9000", "192.168.1.50:8080", "http://192.168.1.50:9000"},
		{"https://localhost:9000", "192.168.1.50", "https://192.168.1.50:9000"},
		{"http://localhost:9000", "[fd00::5]:8080", "http://[fd00::5]:9000"},
		{"http://localhost:9000", "localhost:8080", "http://localhost:9000"},
		{"http://localhost:9000", "127.0.0.1:8080", "http://localhost:9000"},
		{"http://localhost:9000", "backup.example.com", "http://localhost:9000"},
		{"https://s3.example.com", "192.168.1.50:8080", "https://s3.example.com"},
	} {
		srv := mgmt.NewServer(mgmt.Options{DB: db, Keyring: kr, Auth: auth, DataDir: dir, S3Endpoint: tc.configured})
		req := httptest.NewRequest("GET", "/api/setup/status", nil)
		req.Host = tc.host
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		var out struct {
			S3Endpoint string `json:"s3Endpoint"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.S3Endpoint != tc.want {
			t.Errorf("host %s: got %s, want %s", tc.host, out.S3Endpoint, tc.want)
		}
	}
}
