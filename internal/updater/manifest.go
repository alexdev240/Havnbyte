package updater

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// SignManifest computes the SHA-256 hash of binaryPath, builds a canonical Manifest,
// and signs it with the provided Ed25519 private key.
func SignManifest(privKey ed25519.PrivateKey, binaryPath, ver, channel, goos, goarch string) (*SignedManifest, error) {
	if len(privKey) != ed25519.PrivateKeySize {
		return nil, errors.New("updater: invalid Ed25519 private key")
	}
	if ver == "" || goos == "" || goarch == "" {
		return nil, errors.New("updater: version, os, and arch are required")
	}
	if channel == "" {
		channel = "stable"
	}
	sum, err := fileSHA256(binaryPath)
	if err != nil {
		return nil, fmt.Errorf("updater: hash binary: %w", err)
	}
	m := Manifest{
		Version:    ver,
		Channel:    channel,
		OS:         goos,
		Arch:       goarch,
		SHA256Hex:  sum,
		ReleasedAt: time.Now().UTC().Format(time.RFC3339),
	}
	mRaw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	sig := ed25519.Sign(privKey, mRaw)
	return &SignedManifest{
		ManifestJSON: string(mRaw),
		SignatureB64: base64.StdEncoding.EncodeToString(sig),
	}, nil
}

// VerifyArtifactWithCurrent verifies the Ed25519 signature, OS/arch, SHA-256 hash,
// and refuses version downgrades relative to currentVersion unless allowDowngrade is true.
func VerifyArtifactWithCurrent(
	pubKey ed25519.PublicKey,
	sm SignedManifest,
	binaryPath, expectedOS, expectedArch, currentVersion string,
	allowDowngrade bool,
) (*Manifest, error) {
	m, err := VerifyArtifact(pubKey, sm, binaryPath, expectedOS, expectedArch)
	if err != nil {
		return nil, err
	}
	if !allowDowngrade && currentVersion != "" {
		if cmaj, cmin, cpat, okC := parseSemver(currentVersion); okC {
			if tmaj, tmin, tpat, okT := parseSemver(m.Version); okT {
				if compareSemver(tmaj, tmin, tpat, cmaj, cmin, cpat) < 0 {
					return nil, fmt.Errorf("updater: refusing downgrade from %s to %s (use --allow-downgrade to override)", currentVersion, m.Version)
				}
			}
		}
	}
	return m, nil
}

func compareSemver(a1, a2, a3, b1, b2, b3 int) int {
	if a1 != b1 {
		if a1 < b1 {
			return -1
		}
		return 1
	}
	if a2 != b2 {
		if a2 < b2 {
			return -1
		}
		return 1
	}
	if a3 != b3 {
		if a3 < b3 {
			return -1
		}
		return 1
	}
	return 0
}
