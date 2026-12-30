package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	keySize   = 32 // AES-256
	nonceSize = 12 // GCM standard nonce

	argonTime    = 2
	argonMemory  = 64 * 1024 // 64 MiB
	argonThreads = 2
	argonKeyLen  = 32
	saltLen      = 16
)

var (
	ErrInvalidCiphertext = errors.New("crypto: invalid or corrupted ciphertext")
	ErrInvalidKeyLength  = errors.New("crypto: master key must be 32 bytes")
	ErrInvalidHashFormat = errors.New("crypto: invalid password hash format")
)

// Keyring holds the machine-local AES-256-GCM key used to protect secrets at rest.
type Keyring struct {
	key  []byte
	aead cipher.AEAD
}

// NewKeyring constructs a Keyring from a raw 32-byte key.
func NewKeyring(key []byte) (*Keyring, error) {
	if len(key) != keySize {
		return nil, ErrInvalidKeyLength
	}
	cp := make([]byte, keySize)
	copy(cp, key)
	block, err := aes.NewCipher(cp)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Keyring{key: cp, aead: aead}, nil
}

// LoadOrCreateKeyFile loads a base64-encoded 32-byte key from path, or creates it
// atomically with 0600 permissions if it does not exist. The key file must live
// separately from the SQLite database.
func LoadOrCreateKeyFile(path string) (*Keyring, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		raw, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
		if decErr != nil {
			return nil, fmt.Errorf("crypto: decode key file: %w", decErr)
		}
		return NewKeyring(raw)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("crypto: read key file: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("crypto: create key dir: %w", err)
	}

	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("crypto: generate key: %w", err)
	}

	encoded := []byte(base64.StdEncoding.EncodeToString(key) + "\n")
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("crypto: open temp key file: %w", err)
	}
	if _, err := f.Write(encoded); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("crypto: write temp key file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("crypto: sync temp key file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("crypto: close temp key file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("crypto: rename key file: %w", err)
	}
	return NewKeyring(key)
}

// Seal encrypts plaintext with AES-256-GCM using a random nonce and optional AAD.
// Returned bytes are: nonce || ciphertext || tag.
func (k *Keyring) Seal(plaintext, aad []byte) ([]byte, error) {
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := make([]byte, 0, nonceSize+len(plaintext)+k.aead.Overhead())
	out = append(out, nonce...)
	out = k.aead.Seal(out, nonce, plaintext, aad)
	return out, nil
}

// Open decrypts and authenticates bytes produced by Seal.
func (k *Keyring) Open(ciphertext, aad []byte) ([]byte, error) {
	if len(ciphertext) < nonceSize+k.aead.Overhead() {
		return nil, ErrInvalidCiphertext
	}
	nonce := ciphertext[:nonceSize]
	sealed := ciphertext[nonceSize:]
	plain, err := k.aead.Open(nil, nonce, sealed, aad)
	if err != nil {
		return nil, ErrInvalidCiphertext
	}
	return plain, nil
}

// HashPassword hashes a plaintext password with Argon2id using a random 16-byte salt.
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	sum := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(sum),
	), nil
}

// VerifyPassword compares a plaintext password against an Argon2id PHC string in constant time.
func VerifyPassword(password, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, ErrInvalidHashFormat
	}
	var mem uint32
	var iter uint32
	var threads uint8
	for _, kv := range strings.Split(parts[3], ",") {
		pair := strings.SplitN(kv, "=", 2)
		if len(pair) != 2 {
			return false, ErrInvalidHashFormat
		}
		val, err := strconv.ParseUint(pair[1], 10, 32)
		if err != nil {
			return false, ErrInvalidHashFormat
		}
		switch pair[0] {
		case "m":
			mem = uint32(val)
		case "t":
			iter = uint32(val)
		case "p":
			threads = uint8(val)
		}
	}
	if mem == 0 || iter == 0 || threads == 0 {
		return false, ErrInvalidHashFormat
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, ErrInvalidHashFormat
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false, ErrInvalidHashFormat
	}
	got := argon2.IDKey([]byte(password), salt, iter, mem, threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// RandomToken returns a URL-safe random token with n bytes of entropy.
func RandomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// RandomHex returns a lowercase hex random string with n bytes of entropy.
func RandomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	const hexChars = "0123456789abcdef"
	out := make([]byte, n*2)
	for i, b := range buf {
		out[i*2] = hexChars[b>>4]
		out[i*2+1] = hexChars[b&0x0f]
	}
	return string(out), nil
}

// SealWithPassword encrypts plaintext with a key derived from password via Argon2id.
// Format: magic(4) || salt(16) || nonce(12) || ciphertext+tag.
func SealWithPassword(password string, plaintext, aad []byte) ([]byte, error) {
	const magic = "HBE1"
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, keySize)
	kr, err := NewKeyring(key)
	if err != nil {
		return nil, err
	}
	sealed, err := kr.Seal(plaintext, aad)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(magic)+saltLen+len(sealed))
	out = append(out, magic...)
	out = append(out, salt...)
	out = append(out, sealed...)
	return out, nil
}

// OpenWithPassword decrypts an archive created by SealWithPassword.
func OpenWithPassword(password string, data, aad []byte) ([]byte, error) {
	const magic = "HBE1"
	if len(data) < len(magic)+saltLen+nonceSize+16 {
		return nil, ErrInvalidCiphertext
	}
	if string(data[:4]) != magic {
		return nil, ErrInvalidCiphertext
	}
	salt := data[4 : 4+saltLen]
	sealed := data[4+saltLen:]
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, keySize)
	kr, err := NewKeyring(key)
	if err != nil {
		return nil, err
	}
	return kr.Open(sealed, aad)
}
