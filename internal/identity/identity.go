// Package identity is the local user's rapt identity: a handle, a display
// name and an ed25519 signing key. It signs and verifies hub files.
//
// File formats, the signed payload and the .sig layout are specified in
// docs/design.md §4.1. The rules this package keeps:
//   - the private key never appears in output, logs or errors;
//   - an existing file, above all the key, is never overwritten (but
//     identity.json by Rename and SetName, which keep the key), and nothing
//     rapt didn't create is ever chmod-ed;
//   - like ssh, it refuses a key file that isn't the user's own or that
//     group or others can access, and an identity directory they can write;
//   - parsers accept exactly one encoding of each value and fail closed.
package identity

import (
	"bytes"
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
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

const (
	keyFile     = "key.pem"       // PKCS#8 PEM private key, 0600
	infoFile    = "identity.json" // handle, name, public key, 0600
	tempPrefix  = ".tmp-"
	pemType     = "PRIVATE KEY"
	maxFileSize = 4 << 10
	maxNameLen  = 64 // characters
)

// getuid is the uid that must own the identity; tests replace it.
var getuid = os.Getuid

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

// Create stores a new identity in dir, creating dir 0700 if it is missing.
// It keeps a valid key.pem that is already there (newKey false) and
// generates one otherwise. It never overwrites a file: if identity.json
// exists it returns ErrExists.
func Create(dir, handle, name string) (id Identity, newKey bool, err error) {
	if err := errors.Join(ValidHandle(handle), ValidName(name)); err != nil {
		return Identity{}, false, err
	}
	infoPath := filepath.Join(dir, infoFile)
	if _, err := os.Lstat(infoPath); err == nil {
		return Identity{}, false, fmt.Errorf("%w in %s", ErrExists, dir)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Identity{}, false, fmt.Errorf("check %s: %w", infoFile, err)
	}
	// MkdirAll leaves an existing directory alone; checkDir then refuses it
	// if it is loose. rapt never chmods a directory it didn't create.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Identity{}, false, fmt.Errorf("create identity directory: %w", err)
	}
	if err := checkDir(dir); err != nil {
		return Identity{}, false, err
	}
	safefs.RemoveStaleTemps(dir, tempPrefix, getuid())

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

// Rename gives the identity in dir the new handle, keeping its name and
// key: it replaces identity.json atomically, and never touches key.pem.
// It is for an identity no hub knows yet, whose handle is taken on the
// hub it joins; the caller checks that no hub knows it.
func Rename(dir, handle string) (Identity, error) {
	if err := ValidHandle(handle); err != nil {
		return Identity{}, err
	}
	return update(dir, func(id *Identity) { id.Handle = handle })
}

// SetName gives the identity in dir the new display name, keeping its
// handle and key, as Rename does. The hub learns it from a new version of
// the person's card, which an admin approves.
func SetName(dir, name string) (Identity, error) {
	if err := ValidName(name); err != nil {
		return Identity{}, err
	}
	return update(dir, func(id *Identity) { id.Name = name })
}

// update rewrites identity.json in dir with change made to the identity,
// atomically (a temp file renamed over it), never touching key.pem.
func update(dir string, change func(*Identity)) (Identity, error) {
	id, err := Load(dir)
	if err != nil {
		return Identity{}, err
	}
	old := id
	change(&id)
	if id.Handle == old.Handle && id.Name == old.Name {
		return id, nil
	}
	data, err := json.MarshalIndent(info{id.Handle, id.Name, id.PublicKey().String()}, "", "  ")
	if err != nil {
		return Identity{}, fmt.Errorf("encode %s: %w", infoFile, err)
	}
	f, err := os.CreateTemp(dir, tempPrefix) // O_EXCL: never a symlink
	if err != nil {
		return Identity{}, err
	}
	defer os.Remove(f.Name())
	err = f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(append(data, '\n'))
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, infoFile))
	}
	if err != nil {
		return Identity{}, fmt.Errorf("write %s: %w", infoFile, err)
	}
	safefs.SyncDir(dir)
	return id, nil
}

// Load reads and checks the identity in dir: the directory must be safe,
// identity.json valid, and key.pem private to the user and holding the key
// whose public half identity.json names.
func Load(dir string) (Identity, error) {
	if err := checkDir(dir); err != nil {
		return Identity{}, err
	}
	data, err := readSmall(filepath.Join(dir, infoFile), nil)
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
		return fmt.Errorf("invalid handle %.40q: use 2-32 characters from a-z, 0-9 and -, starting with a letter, without a trailing or doubled -", h)
	}
	return nil
}

// ValidName checks a display name: 1–64 printable characters, no leading,
// trailing or doubled space, so a name can't pass for two table columns. Other people's terminals show it, so control characters
// (escape sequences, newlines, bidi overrides) are refused.
func ValidName(name string) error {
	switch {
	case name == "" || name != strings.TrimSpace(name) || strings.Contains(name, "  "):
		return errors.New("invalid name: it must not be empty, start or end with a space, or have two spaces in a row")
	case !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxNameLen:
		return fmt.Errorf("invalid name: use at most %d characters of valid UTF-8", maxNameLen)
	case strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0:
		return errors.New("invalid name: it contains a control or non-printing character")
	}
	return nil
}

// checkDir refuses an identity directory that isn't the user's own or that
// group or others can write, since they could swap the files in it. Like
// ssh, it follows a symlink.
func checkDir(dir string) error {
	if err := safefs.CheckDir(dir, getuid(), 0o022, true); err != nil {
		return fmt.Errorf("identity directory: %w", err)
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
// isn't the user's own or that group or others have any access to (on
// Windows: that any other account's ACL entry lets in). Errors never quote
// the file.
func readKey(path string) (ed25519.PrivateKey, error) {
	data, err := readSmall(path, func(f *os.File, st fs.FileInfo) error {
		return errors.Join(safefs.CheckOwner(path, st, getuid(), 0o077), safefs.CheckPrivate(path, f))
	})
	if err != nil {
		return nil, fmt.Errorf("read key: %w", err)
	}
	// Exactly one block: the header first, nothing after the END line but
	// its newline. The parser's own error is dropped: it might quote key
	// material.
	bad := fmt.Errorf("%s is not an unencrypted PKCS#8 PEM ed25519 private key", path)
	block, rest := pem.Decode(data)
	if !bytes.HasPrefix(data, []byte("-----BEGIN "+pemType+"-----\n")) || block == nil ||
		block.Type != pemType || len(block.Headers) != 0 || len(rest) != 0 {
		return nil, bad
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := k.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, bad
	}
	return key, nil
}

// readSmall reads a regular file of at most maxFileSize bytes. It opens
// with O_NONBLOCK so a FIFO can't hang it, then checks the opened file with
// fstat (no race with the path) and with check, if set.
func readSmall(path string, check func(*os.File, fs.FileInfo) error) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if check != nil {
		if err := check(f, st); err != nil {
			return nil, err
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err == nil && len(data) > maxFileSize {
		err = fmt.Errorf("%s is larger than %d bytes", path, maxFileSize)
	}
	return data, err
}

// writeNew writes data to a new file at path, private to the user (mode
// 0600; on Windows an ACL for the user alone), atomically and without ever
// replacing an existing file: it writes and syncs a temp file in the same
// directory, then hard-links it to path. The link fails with fs.ErrExist if
// path exists, where a rename would silently replace it.
func writeNew(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := createTemp(dir)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Link(f.Name(), path)
	}
	if err == nil {
		safefs.SyncDir(dir)
	}
	return err
}

// createTemp creates a new private file named tempPrefix and random
// letters in dir (safefs.CreatePrivate: never a symlink, and on Windows
// private from the moment it exists).
func createTemp(dir string) (*os.File, error) {
	for {
		f, err := safefs.CreatePrivate(filepath.Join(dir, tempPrefix+rand.Text()))
		if !errors.Is(err, fs.ErrExist) {
			return f, err
		}
	}
}
