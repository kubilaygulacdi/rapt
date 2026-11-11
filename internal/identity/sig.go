package identity

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

const (
	// sigTag is the .sig file's first line and the payload's domain tag.
	sigTag         = "poke-sig-v1"
	maxSigFileSize = 1 << 10
	maxPathLen     = 4096
)

// Sig is a parsed .sig file.
type Sig struct {
	Signer string // the signer's handle; part of the signed payload
	Key    string // fingerprint of the signing key; a hint, not signed
	Value  []byte // the 64-byte ed25519 signature
}

// SigPath is where the author's signature of a hub file goes.
func SigPath(file string) string { return file + ".sig" }

// CountersigPath is where another signer's signature of the same file goes,
// such as an admin's countersignature of a people card. It is a new file, so
// countersigning never edits one.
func CountersigPath(file, handle string) string { return file + "." + handle + ".sig" }

// Sign signs content as the hub file at path and returns the .sig file.
func (id Identity) Sign(path string, content []byte) ([]byte, error) {
	if len(id.key) != ed25519.PrivateKeySize {
		return nil, errors.New("sign: identity has no key")
	}
	if err := errors.Join(ValidHandle(id.Handle), checkPath(path)); err != nil {
		return nil, fmt.Errorf("sign: %w", err)
	}
	return Sig{
		Signer: id.Handle,
		Key:    id.PublicKey().Fingerprint(),
		Value:  ed25519.Sign(id.key, payload(sigTag, id.Handle, path, content)),
	}.encode(), nil
}

// Verify checks that sig is a signature by pub of content as the hub file at
// path. The caller picks pub (from the registry), never the .sig: its key
// line is only a hint, and a key line naming another key fails. Anything
// malformed fails.
func Verify(pub PublicKey, path string, content, sig []byte) error {
	if pub == (PublicKey{}) {
		return errors.New("verify: no public key")
	}
	if err := checkPath(path); err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	s, err := ParseSig(sig)
	if err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	if s.Key != pub.Fingerprint() {
		return fmt.Errorf("verify: signed with key %s, want %s", s.Key, pub.Fingerprint())
	}
	if !ed25519.Verify(pub[:], payload(sigTag, s.Signer, path, content), s.Value) {
		return errors.New("verify: signature does not match")
	}
	return nil
}

// ParseSig parses a .sig file. It accepts only the exact bytes Sign writes:
// four LF-terminated lines, a valid handle, canonical base64, nothing more.
func ParseSig(b []byte) (Sig, error) {
	lines := strings.Split(string(b), "\n")
	if len(b) > maxSigFileSize || len(lines) != 5 || lines[0] != sigTag || lines[4] != "" {
		return Sig{}, errors.New("malformed .sig: want four lines, the first " + sigTag)
	}
	signer, okSigner := strings.CutPrefix(lines[1], "signer: ")
	key, okKey := strings.CutPrefix(lines[2], "key: ")
	val, okVal := strings.CutPrefix(lines[3], "sig: ")
	v, err := base64.StdEncoding.DecodeString(val)
	switch {
	case !okSigner || ValidHandle(signer) != nil:
		return Sig{}, errors.New("malformed .sig: bad signer line")
	case !okKey || !validFingerprint(key):
		return Sig{}, errors.New("malformed .sig: bad key line")
	case !okVal || err != nil || len(v) != ed25519.SignatureSize || base64.StdEncoding.EncodeToString(v) != val:
		return Sig{}, errors.New("malformed .sig: bad sig line")
	}
	return Sig{Signer: signer, Key: key, Value: v}, nil
}

func (s Sig) encode() []byte {
	return fmt.Appendf(nil, "%s\nsigner: %s\nkey: %s\nsig: %s\n",
		sigTag, s.Signer, s.Key, base64.StdEncoding.EncodeToString(s.Value))
}

// payload is the message ed25519 signs: four fields, each a big-endian
// uint32 length followed by the bytes, so no two inputs encode alike:
// the domain tag, the signer's handle, the hub path and SHA-256(content).
func payload(tag, signer, path string, content []byte) []byte {
	sum := sha256.Sum256(content)
	var b []byte
	for _, f := range [][]byte{[]byte(tag), []byte(signer), []byte(path), sum[:]} {
		b = binary.BigEndian.AppendUint32(b, uint32(len(f)))
		b = append(b, f...)
	}
	return b
}

// checkPath accepts only a clean, relative, slash-separated hub path, so a
// file has exactly one name that can be signed.
func checkPath(p string) error {
	if p == "." || len(p) > maxPathLen || !fs.ValidPath(p) {
		return fmt.Errorf("invalid hub path %.80q: want a clean relative path such as people/ada.json", p)
	}
	return nil
}
