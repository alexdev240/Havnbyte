package crypto

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKeyringSealOpenAndAAD(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "master.key")
	kr1, err := LoadOrCreateKeyFile(keyPath)
	if err != nil {
		t.Fatalf("LoadOrCreateKeyFile create: %v", err)
	}
	kr2, err := LoadOrCreateKeyFile(keyPath)
	if err != nil {
		t.Fatalf("LoadOrCreateKeyFile reload: %v", err)
	}

	plain := []byte("top-secret-refresh-token")
	aad := []byte("setting:google_oauth")
	ct, err := kr1.Seal(plain, aad)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	got, err := kr2.Open(ct, aad)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if string(got) != string(plain) {
		t.Fatalf("got %q, want %q", got, plain)
	}
	if _, err := kr2.Open(ct, []byte("wrong-aad")); err == nil {
		t.Fatal("expected error with wrong AAD")
	}
	ct[len(ct)-1] ^= 0xff
	if _, err := kr2.Open(ct, aad); err == nil {
		t.Fatal("expected error with tampered ciphertext")
	}
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("key file missing: %v", err)
	}
}

func TestPasswordHashAndVerify(t *testing.T) {
	h, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	ok, err := VerifyPassword("correct horse battery staple", h)
	if err != nil || !ok {
		t.Fatalf("VerifyPassword valid: ok=%v err=%v", ok, err)
	}
	ok, err = VerifyPassword("wrong password", h)
	if err != nil || ok {
		t.Fatalf("VerifyPassword wrong: ok=%v err=%v", ok, err)
	}
}

func TestPasswordExportSealOpen(t *testing.T) {
	payload := []byte(`{"buckets":["amp","coolify"]}`)
	sealed, err := SealWithPassword("export-passphrase-123", payload, []byte("hb-export"))
	if err != nil {
		t.Fatalf("SealWithPassword: %v", err)
	}
	opened, err := OpenWithPassword("export-passphrase-123", sealed, []byte("hb-export"))
	if err != nil {
		t.Fatalf("OpenWithPassword: %v", err)
	}
	if string(opened) != string(payload) {
		t.Fatalf("got %q, want %q", opened, payload)
	}
	if _, err := OpenWithPassword("wrong-pass", sealed, []byte("hb-export")); err == nil {
		t.Fatal("expected error with wrong password")
	}
}
