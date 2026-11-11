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
	sigTag = "poke-sig-v1"
	// MaxSigSize is the largest .sig file ParseSig accepts. Read at most
	// MaxSigSize+1 bytes of one to see whether it is too large.
	MaxSigSize = 1 << 10
	maxPathLen = 4096
	pathChars  = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-"
)

// Purpose says what a signature claims. It is signed, so an author
// signature can't pass as a countersignature.
type Purpose string

const (
	Author      Purpose = "author"      // the signer wrote the file
	Countersign Purpose = "countersign" // the signer approves another's file
)

// Target is what a signature is bound to besides the signer and content.
type Target struct {
	Hub     string  // the hub id from hub.json; see ValidHubID
	Path    string  // the signed file's hub-relative path
	Purpose Purpose // Author or Countersign
}

// Sig is a parsed .sig file.
type Sig struct {
	Purpose Purpose
	Signer  string // the signer's handle
	Key     string // fingerprint of the signing key; a hint, not signed
	Value   []byte // the 64-byte ed25519 signature
}

// SigPath is where signer's signature of the hub file at path goes:
// <path>.sig for the author, <path>.sig.d/<signer>.sig for a
// countersignature. checkPath reserves both forms, so no signed file and no
// two signatures share a name.
func SigPath(path string, p Purpose, signer string) (string, error) {
	if err := errors.Join(checkPath(path), checkPurpose(p), ValidHandle(signer)); err != nil {
		return "", err
	}
	if p == Author {
		return path + ".sig", nil
	}
	return path + ".sig.d/" + signer + ".sig", nil
}

// Sign signs content as the file t names and returns the .sig file.
func (id Identity) Sign(t Target, content []byte) ([]byte, error) {
	if len(id.key) != ed25519.PrivateKeySize {
		return nil, errors.New("sign: identity has no key")
	}
	if err := errors.Join(ValidHandle(id.Handle), t.check()); err != nil {
		return nil, fmt.Errorf("sign: %w", err)
	}
	return Sig{
		Purpose: t.Purpose,
		Signer:  id.Handle,
		Key:     id.PublicKey().Fingerprint(),
		Value:   ed25519.Sign(id.key, payload(sigTag, t, id.Handle, content)),
	}.encode(), nil
}

// Verify checks that sig is signer's signature, made with pub, of content as
// the file t names. The caller takes pub and signer from the registry, never
// from the .sig: its key line is only a hint, and one naming another key
// fails. Anything malformed fails.
func Verify(pub PublicKey, signer string, t Target, content, sig []byte) error {
	if hasSmallOrder(pub) {
		return errors.New("verify: weak (small-order) public key")
	}
	if err := t.check(); err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	s, err := ParseSig(sig)
	switch {
	case err != nil:
		return fmt.Errorf("verify: %w", err)
	case s.Purpose != t.Purpose:
		return fmt.Errorf("verify: .sig is for %s, want %s", s.Purpose, t.Purpose)
	case s.Signer != signer:
		return fmt.Errorf("verify: .sig is signed by %s, want %.40q", s.Signer, signer)
	case s.Key != pub.Fingerprint():
		return fmt.Errorf("verify: .sig is signed with key %s, want %s", s.Key, pub.Fingerprint())
	case !ed25519.Verify(pub[:], payload(sigTag, t, s.Signer, content), s.Value):
		return errors.New("verify: signature does not match")
	}
	return nil
}

// ParseSig parses a .sig file. It accepts only the exact bytes Sign writes:
// five LF-terminated lines, known values, canonical base64, nothing more.
func ParseSig(b []byte) (Sig, error) {
	if len(b) > MaxSigSize { // before any work on b
		return Sig{}, fmt.Errorf("malformed .sig: larger than %d bytes", MaxSigSize)
	}
	lines := strings.Split(string(b), "\n")
	if len(lines) != 6 || lines[0] != sigTag || lines[5] != "" {
		return Sig{}, errors.New("malformed .sig: want five lines, the first " + sigTag)
	}
	purpose, okPurpose := strings.CutPrefix(lines[1], "purpose: ")
	signer, okSigner := strings.CutPrefix(lines[2], "signer: ")
	key, okKey := strings.CutPrefix(lines[3], "key: ")
	val, okVal := strings.CutPrefix(lines[4], "sig: ")
	v, err := base64.StdEncoding.DecodeString(val)
	switch {
	case !okPurpose || checkPurpose(Purpose(purpose)) != nil:
		return Sig{}, errors.New("malformed .sig: bad purpose line")
	case !okSigner || ValidHandle(signer) != nil:
		return Sig{}, errors.New("malformed .sig: bad signer line")
	case !okKey || !validFingerprint(key):
		return Sig{}, errors.New("malformed .sig: bad key line")
	case !okVal || err != nil || len(v) != ed25519.SignatureSize || base64.StdEncoding.EncodeToString(v) != val:
		return Sig{}, errors.New("malformed .sig: bad sig line")
	}
	return Sig{Purpose: Purpose(purpose), Signer: signer, Key: key, Value: v}, nil
}

func (s Sig) encode() []byte {
	return fmt.Appendf(nil, "%s\npurpose: %s\nsigner: %s\nkey: %s\nsig: %s\n",
		sigTag, s.Purpose, s.Signer, s.Key, base64.StdEncoding.EncodeToString(s.Value))
}

// payload is the message ed25519 signs: six fields, each a big-endian
// uint32 length followed by the bytes, so no two inputs encode alike: the
// domain tag, hub id, purpose, signer's handle, path and SHA-256(content).
func payload(tag string, t Target, signer string, content []byte) []byte {
	sum := sha256.Sum256(content)
	var b []byte
	for _, f := range []string{tag, t.Hub, string(t.Purpose), signer, t.Path, string(sum[:])} {
		b = binary.BigEndian.AppendUint32(b, uint32(len(f)))
		b = append(b, f...)
	}
	return b
}

// ValidHubID checks a hub id: 16–64 characters from a–z and 0–9. It is
// opaque; hub init writes a random one into hub.json.
func ValidHubID(s string) error {
	ok := len(s) >= 16 && len(s) <= 64
	for i := 0; ok && i < len(s); i++ {
		ok = s[i] >= 'a' && s[i] <= 'z' || s[i] >= '0' && s[i] <= '9'
	}
	if !ok {
		return fmt.Errorf("invalid hub id %.70q: want 16-64 characters from a-z and 0-9", s)
	}
	return nil
}

func (t Target) check() error {
	return errors.Join(ValidHubID(t.Hub), checkPath(t.Path), checkPurpose(t.Purpose))
}

func checkPurpose(p Purpose) error {
	if p != Author && p != Countersign {
		return fmt.Errorf("invalid purpose %.20q: want %s or %s", p, Author, Countersign)
	}
	return nil
}

// ValidHubPath checks the rule every hub file name follows: a clean,
// relative, slash-separated path of at most 4096 bytes whose segments use
// [A-Za-z0-9._-], so a file has exactly one name (apart from case). The hub
// transport and signatures share it.
func ValidHubPath(p string) error {
	ok := p != "." && len(p) <= maxPathLen && fs.ValidPath(p)
	for seg := range strings.SplitSeq(p, "/") {
		ok = ok && strings.Trim(seg, pathChars) == ""
	}
	if !ok {
		return fmt.Errorf("invalid hub path %.80q: want a clean relative path of [A-Za-z0-9._-] segments, such as people/ada.json", p)
	}
	return nil
}

// checkPath accepts a signable path: a valid hub path that isn't reserved
// for signatures, so neither a name ending in .sig nor one with a segment
// ending in .sig.d.
func checkPath(p string) error {
	if err := ValidHubPath(p); err != nil {
		return err
	}
	if strings.HasSuffix(p, ".sig") || strings.Contains(p+"/", ".sig.d/") {
		return fmt.Errorf("invalid hub path %.80q: names ending in .sig and segments ending in .sig.d are reserved for signatures", p)
	}
	return nil
}
