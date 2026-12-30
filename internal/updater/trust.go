package updater

// PinnedPublicKeyB64 holds the base64-encoded Ed25519 release trust root public key.
// It is intentionally empty in source control and development builds.
// Inject the real public key ONLY at release build time via:
//
//	-ldflags "-X github.com/alexdev240/havnbyte/internal/updater.PinnedPublicKeyB64=<base64>"
var PinnedPublicKeyB64 = ""
