// Package identity is the local user's poke identity: a handle, a display
// name and an ed25519 signing key. It signs and verifies hub files.
//
// File formats, the signed payload and the .sig layout are specified in
// docs/design.md §4.1. The rules this package keeps:
//   - the private key never appears in output, logs or errors;
//   - an existing file, above all the key, is never overwritten;
//   - a key file that group or others can access is refused, as ssh does;
//   - parsers accept exactly one encoding of each value and fail closed.
package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kubilaygulacdi/poke/internal/config"
)

const (
	keyFile        = "key.pem"       // PKCS#8 PEM private key, 0600
	infoFile       = "identity.json" // handle, name, public key, 0600
	pemType        = "PRIVATE KEY"
	maxKeyFileSize = 4 << 10
	maxNameLen     = 64 // characters
)

// ErrExists is returned by Create when the directory already holds an
// identity.
var ErrExists = errors.New("an identity already exists")

// Identity is the local user. Its private key is unexported, and Format
// prints only the handle and public key, so fmt can't leak the key.
type Identity struct {
	Handle string
	Name   string
	key    ed25519.PrivateKey
}

// info is the content of identity.json.
type info struct {
	Handle    string `json:"handle"`
	Name      string `json:"name"`
	PublicKey string `json:"public_key"`
}

// Dir is where the identity lives: <config>/identity.
func Dir(p config.Paths) string { return filepath.Join(p.Config, "identity") }

// Create stores a new identity in dir, creating dir 0700. It keeps a valid
// key.pem that is already there (newKey false) and generates one otherwise.
// It never overwrites a file: if identity.json exists it returns ErrExists.
func Create(dir, handle, name string) (id Identity, newKey bool, err error) {
	if err := ValidHandle(handle); err != nil {
		return Identity{}, false, err
	}
	if err := ValidName(name); err != nil {
		return Identity{}, false, err
	}
	infoPath := filepath.Join(dir, infoFile)
	if _, err := os.Lstat(infoPath); err == nil {
		return Identity{}, false, fmt.Errorf("%w in %s", ErrExists, dir)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Identity{}, false, fmt.Errorf("check %s: %w", infoFile, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Identity{}, false, fmt.Errorf("create identity directory: %w", err)
	}
	// MkdirAll leaves an existing directory's mode alone; tighten it.
	if err := os.Chmod(dir, 0o700); err != nil {
		return Identity{}, false, fmt.Errorf("restrict identity directory: %w", err)
	}

	key, err := readKey(filepath.Join(dir, keyFile))
	if errors.Is(err, fs.ErrNotExist) {
		key, err = generateKey(filepath.Join(dir, keyFile))
		newKey = true
	}
	if err != nil {
		return Identity{}, false, err
	}

	id = Identity{Handle: handle, Name: name, key: key}
	data, err := json.MarshalIndent(info{handle, name, id.PublicKey().String()}, "", "  ")
	if err != nil {
		return Identity{}, false, fmt.Errorf("encode %s: %w", infoFile, err)
	}
	if err := writeNew(infoPath, append(data, '\n')); errors.Is(err, fs.ErrExist) {
		return Identity{}, false, fmt.Errorf("%w in %s", ErrExists, dir)
	} else if err != nil {
		return Identity{}, false, fmt.Errorf("write %s: %w", infoFile, err)
	}
	return id, newKey, nil
}

// Load reads and checks the identity in dir: identity.json must be valid,
// and key.pem must be private to the user and hold the key whose public half
// identity.json names.
func Load(dir string) (Identity, error) {
	data, err := os.ReadFile(filepath.Join(dir, infoFile))
	if err != nil {
		return Identity{}, fmt.Errorf("read identity: %w", err)
	}
	var in info
	if err := json.Unmarshal(data, &in); err != nil {
		return Identity{}, fmt.Errorf("parse %s: %w", infoFile, err)
	}
	if err := errors.Join(ValidHandle(in.Handle), ValidName(in.Name)); err != nil {
		return Identity{}, fmt.Errorf("%s: %w", infoFile, err)
	}
	pub, err := ParsePublicKey(in.PublicKey)
	if err != nil {
		return Identity{}, fmt.Errorf("%s: %w", infoFile, err)
	}
	key, err := readKey(filepath.Join(dir, keyFile))
	if err != nil {
		return Identity{}, err
	}
	id := Identity{Handle: in.Handle, Name: in.Name, key: key}
	if id.PublicKey() != pub {
		return Identity{}, fmt.Errorf("%s does not hold the key named in %s", keyFile, infoFile)
	}
	return id, nil
}

// PublicKey is the public half of the signing key; zero if there is none.
func (id Identity) PublicKey() PublicKey {
	var pub PublicKey
	if len(id.key) == ed25519.PrivateKeySize {
		copy(pub[:], id.key.Public().(ed25519.PublicKey))
	}
	return pub
}

// Format prints the handle and public key for every verb, never the private
// key.
func (id Identity) Format(f fmt.State, _ rune) {
	fmt.Fprintf(f, "%s (%s)", id.Handle, id.PublicKey())
}

// ValidHandle checks a handle: 2–32 characters from a–z, 0–9 and '-',
// starting with a letter, with no trailing or doubled '-'. That is
// ^[a-z][a-z0-9]*(-[a-z0-9]+)*$, the rule message front matter uses.
func ValidHandle(h string) error {
	ok := len(h) >= 2 && len(h) <= 32 && h[0] >= 'a' && h[0] <= 'z' &&
		h[len(h)-1] != '-' && !strings.Contains(h, "--")
	for i := 1; ok && i < len(h); i++ {
		c := h[i]
		ok = c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-'
	}
	if !ok {
		return fmt.Errorf("invalid handle %q: use 2-32 characters from a-z, 0-9 and -, starting with a letter, without a trailing or doubled -", h)
	}
	return nil
}

// ValidName checks a display name: 1–64 printable characters, no leading or
// trailing space. Other people's terminals show it, so control characters
// (escape sequences, newlines, bidi overrides) are refused.
func ValidName(name string) error {
	switch {
	case name == "" || name != strings.TrimSpace(name):
		return errors.New("invalid name: it must not be empty or start or end with a space")
	case !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxNameLen:
		return fmt.Errorf("invalid name: use at most %d characters of valid UTF-8", maxNameLen)
	case strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0:
		return errors.New("invalid name: it contains a control or non-printing character")
	}
	return nil
}

// generateKey makes a new key with crypto/rand and writes it to path as
// PKCS#8 PEM, failing if path exists.
func generateKey(path string) (ed25519.PrivateKey, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("encode key: %w", err)
	}
	if err := writeNew(path, pem.EncodeToMemory(&pem.Block{Type: pemType, Bytes: der})); err != nil {
		return nil, fmt.Errorf("write %s: %w", keyFile, err)
	}
	return key, nil
}

// readKey reads the private key at path. Like ssh, it refuses a file that
// group or others have any access to. Errors never quote the file.
func readKey(path string) (ed25519.PrivateKey, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read key: %w", err)
	}
	defer f.Close()
	st, err := f.Stat() // the opened file, so no swap between check and read
	if err != nil {
		return nil, fmt.Errorf("read key: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if perm := st.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("permissions %#o for %s are too open: the private key must be accessible only by you; run: chmod 600 %s", perm, path, path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxKeyFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("read key: %w", err)
	}
	// The parser's own error is dropped: it might quote key material.
	bad := fmt.Errorf("%s is not an unencrypted PKCS#8 PEM ed25519 private key", path)
	block, rest := pem.Decode(data)
	if len(data) > maxKeyFileSize || block == nil || block.Type != pemType ||
		len(block.Headers) != 0 || strings.TrimSpace(string(rest)) != "" {
		return nil, bad
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := k.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, bad
	}
	return key, nil
}

// writeNew writes data to a new file at path, mode 0600, atomically and
// without ever replacing an existing file: it writes and syncs a temp file in
// the same directory, then hard-links it to path. The link fails with
// fs.ErrExist if path exists, where a rename would silently replace it.
func writeNew(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Link(f.Name(), path)
}
