package identity

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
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

// smallOrder is libsodium's has_small_order blocklist: the y-coordinates
// (little-endian, sign bit cleared) of all eight points of order 1, 2, 4 or
// 8, plus p and p+1, the non-canonical encodings of 0 and 1 that Go's
// decoder also accepts. A small-order key yields signatures that verify for
// many messages; with R = identity and S = 0, for any message at all.
var smallOrder = []string{
	"0000000000000000000000000000000000000000000000000000000000000000", // 0: order 4
	"0100000000000000000000000000000000000000000000000000000000000000", // 1: order 1
	"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05", // order 8
	"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a", // order 8
	"ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // p-1: order 2
	"edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // p: order 4
	"eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // p+1: order 1
}

// hasSmallOrder reports whether k encodes a point of small order, with
// either sign of x.
func hasSmallOrder(k PublicKey) bool {
	k[31] &= 0x7f
	return slices.Contains(smallOrder, hex.EncodeToString(k[:]))
}

// ParsePublicKey parses the text form. It accepts only the canonical
// encoding, the one String returns, and refuses small-order keys.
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
	if hasSmallOrder(k) {
		return PublicKey{}, errors.New("invalid public key: a weak (small-order) key")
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

// TypedMin is the fewest trailing characters of a fingerprint a person may
// type to confirm it: 16 base64 characters fix 94 bits, out of reach of a
// key ground to match them, where 8 (46 bits) were not.
const TypedMin = 16

// validFingerprint reports whether s is a canonical fingerprint.
func validFingerprint(s string) bool {
	b64, ok := strings.CutPrefix(s, fpPrefix)
	b, err := base64.RawStdEncoding.DecodeString(b64)
	return ok && err == nil && len(b) == sha256.Size && base64.RawStdEncoding.EncodeToString(b) == b64
}
