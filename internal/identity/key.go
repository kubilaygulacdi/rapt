package identity

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

const (
	pubPrefix = "ed25519:"
	fpPrefix  = "SHA256:"
)

// PublicKey is an ed25519 public key. Its text form, used on people cards,
// is "ed25519:" plus the 32 bytes in padded standard base64. Being an array,
// it always has the length crypto/ed25519 needs, so Verify can't panic.
type PublicKey [ed25519.PublicKeySize]byte

// ParsePublicKey parses the text form. It accepts only the canonical
// encoding, the one String returns, and refuses the all-zero key.
func ParsePublicKey(s string) (PublicKey, error) {
	var k PublicKey
	b64, ok := strings.CutPrefix(s, pubPrefix)
	b, err := base64.StdEncoding.DecodeString(b64)
	// Re-encoding catches what the decoder tolerates: CR/LF and non-zero
	// padding bits.
	if !ok || err != nil || len(b) != len(k) || base64.StdEncoding.EncodeToString(b) != b64 {
		return PublicKey{}, fmt.Errorf("invalid public key %.80q: want ed25519:<44 characters of base64>", s)
	}
	copy(k[:], b)
	if k == (PublicKey{}) {
		return PublicKey{}, errors.New("invalid public key: all zero")
	}
	return k, nil
}

// String is the text form, "ed25519:<base64>".
func (k PublicKey) String() string {
	return pubPrefix + base64.StdEncoding.EncodeToString(k[:])
}

// Fingerprint is the short form for display and for .sig hints, in the style
// of ssh: "SHA256:" plus the unpadded standard base64 of SHA-256 over the
// text form.
func (k PublicKey) Fingerprint() string {
	sum := sha256.Sum256([]byte(k.String()))
	return fpPrefix + base64.RawStdEncoding.EncodeToString(sum[:])
}

// validFingerprint reports whether s is a canonical fingerprint.
func validFingerprint(s string) bool {
	b64, ok := strings.CutPrefix(s, fpPrefix)
	b, err := base64.RawStdEncoding.DecodeString(b64)
	return ok && err == nil && len(b) == sha256.Size && base64.RawStdEncoding.EncodeToString(b) == b64
}
