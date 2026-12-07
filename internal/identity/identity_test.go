package identity

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// newDir returns an identity directory under a fresh temp dir, never under
// the real home.
func newDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "config", "identity")
}

func mustCreate(t *testing.T, dir string) Identity {
	t.Helper()
	id, newKey, err := Create(dir, "ada", "Ada Lovelace")
	if err != nil || !newKey {
		t.Fatalf("Create() newKey %v, error %v", newKey, err)
	}
	return id
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func chmod(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func mode(t *testing.T, path string) fs.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode() & (fs.ModeDir | fs.ModePerm)
}

func TestCreateLoad(t *testing.T) {
	dir := newDir(t)
	id := mustCreate(t, dir)

	for path, want := range map[string]fs.FileMode{
		filepath.Dir(dir):            fs.ModeDir | 0o700,
		dir:                          fs.ModeDir | 0o700,
		filepath.Join(dir, keyFile):  0o600,
		filepath.Join(dir, infoFile): 0o600,
	} {
		if got := mode(t, path); got != want {
			t.Errorf("%s mode %v, want %v", path, got, want)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("identity dir has %d entries, want 2 (a temp file left behind?)", len(entries))
	}

	got, err := Load(dir)
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if got.Handle != "ada" || got.Name != "Ada Lovelace" || got.PublicKey() != id.PublicKey() || !bytes.Equal(got.key, id.key) {
		t.Errorf("Load() = %v %q, want %v %q", got, got.Name, id, id.Name)
	}
}

func TestCreateRefusesExisting(t *testing.T) {
	dir := newDir(t)
	mustCreate(t, dir)
	key, info := readFile(t, filepath.Join(dir, keyFile)), readFile(t, filepath.Join(dir, infoFile))

	if _, _, err := Create(dir, "bora", "Bora"); !errors.Is(err, ErrExists) {
		t.Fatalf("second Create() error %v, want ErrExists", err)
	}
	if !bytes.Equal(readFile(t, filepath.Join(dir, keyFile)), key) || !bytes.Equal(readFile(t, filepath.Join(dir, infoFile)), info) {
		t.Error("second Create() changed the stored identity")
	}
}

// TestRename: a new handle, the same name and key; a bad handle changes
// nothing.
func TestRename(t *testing.T) {
	dir := newDir(t)
	id := mustCreate(t, dir)
	key, info := readFile(t, filepath.Join(dir, keyFile)), readFile(t, filepath.Join(dir, infoFile))
	if _, err := Rename(dir, "Ada!"); err == nil {
		t.Fatal("Rename to a bad handle passed")
	}
	if !bytes.Equal(readFile(t, filepath.Join(dir, infoFile)), info) {
		t.Fatal("a refused Rename changed identity.json")
	}
	got, err := Rename(dir, "ada2")
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range []Identity{got, loaded} {
		if g.Handle != "ada2" || g.Name != id.Name || g.PublicKey() != id.PublicKey() {
			t.Errorf("after Rename: %v %q", g, g.Name)
		}
	}
	if !bytes.Equal(readFile(t, filepath.Join(dir, keyFile)), key) {
		t.Error("Rename changed the key")
	}
	if got := mode(t, filepath.Join(dir, infoFile)); runtime.GOOS != "windows" && got != 0o600 {
		t.Errorf("identity.json mode %v", got)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("identity dir has %d entries, want 2", len(entries))
	}
}

// TestSetName: a new name, the same handle and key.
func TestSetName(t *testing.T) {
	dir := newDir(t)
	id := mustCreate(t, dir)
	if _, err := SetName(dir, " Ada"); err == nil {
		t.Error("a bad name passed")
	}
	if _, err := SetName(dir, "Ada Byron"); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil || got.Handle != "ada" || got.Name != "Ada Byron" || got.PublicKey() != id.PublicKey() {
		t.Errorf("after SetName: %v %q %v", got, got.Name, err)
	}
}

func TestCreateKeepsExistingKey(t *testing.T) {
	dir := newDir(t)
	first := mustCreate(t, dir)
	key := readFile(t, filepath.Join(dir, keyFile))
	if err := os.Remove(filepath.Join(dir, infoFile)); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(dir, tempPrefix+"123")
	writeFile(t, stale, key) // as if a Create was interrupted

	id, newKey, err := Create(dir, "ada", "Ada")
	if err != nil || newKey {
		t.Fatalf("Create() newKey %v, error %v; want the existing key kept", newKey, err)
	}
	if id.PublicKey() != first.PublicKey() || !bytes.Equal(readFile(t, filepath.Join(dir, keyFile)), key) {
		t.Error("Create() replaced the existing key")
	}
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Create() left the stale temp file %s (stat error %v)", stale, err)
	}
}

func TestCreateRefusesBadExistingKey(t *testing.T) {
	dir := newDir(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, keyFile), []byte("not a key"))
	if _, _, err := Create(dir, "ada", "Ada"); err == nil {
		t.Fatal("Create() accepted a malformed existing key")
	}
	if got := readFile(t, filepath.Join(dir, keyFile)); string(got) != "not a key" {
		t.Error("Create() overwrote the existing key file")
	}
}

// An existing identity dir that group or others can write is refused and
// left as it is: rapt never chmods what it didn't create.
func TestDirPermissions(t *testing.T) {
	for _, tt := range []struct {
		perm fs.FileMode
		ok   bool
	}{
		{0o700, true}, {0o750, true}, {0o755, true},
		{0o770, false}, {0o720, false}, {0o702, false}, {0o777, false},
	} {
		t.Run(fmt.Sprintf("%#o", tt.perm), func(t *testing.T) {
			dir := newDir(t)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			chmod(t, dir, tt.perm)
			_, _, err := Create(dir, "ada", "Ada")
			checkRefusal(t, "Create()", err, tt.ok, "chmod 700 "+dir)
			if got := mode(t, dir); got != fs.ModeDir|tt.perm {
				t.Errorf("Create() changed the directory mode to %v", got)
			}
			if tt.ok {
				return
			}
			// Load refuses the same directory once it holds an identity.
			chmod(t, dir, 0o700)
			mustCreate(t, dir)
			chmod(t, dir, tt.perm)
			_, err = Load(dir)
			checkRefusal(t, "Load()", err, false, "chmod 700 "+dir)
		})
	}
}

func checkRefusal(t *testing.T, what string, err error, ok bool, want string) {
	t.Helper()
	if ok && err != nil {
		t.Errorf("%s error: %v", what, err)
	}
	if !ok && (err == nil || !strings.Contains(err.Error(), want)) {
		t.Errorf("%s error %v, want a refusal saying %q", what, err, want)
	}
}

func TestWriteNewNeverReplaces(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := writeNew(path, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := writeNew(path, []byte("two")); !errors.Is(err, fs.ErrExist) {
		t.Errorf("writeNew over an existing file: error %v, want fs.ErrExist", err)
	}
	if got := readFile(t, path); string(got) != "one" {
		t.Errorf("file holds %q, want %q", got, "one")
	}
}

func TestLoadKeyPermissions(t *testing.T) {
	for _, tt := range []struct {
		perm fs.FileMode
		ok   bool
	}{
		{0o600, true}, {0o400, true}, {0o700, true},
		{0o644, false}, {0o640, false}, {0o604, false}, {0o620, false}, {0o602, false}, {0o666, false},
	} {
		t.Run(fmt.Sprintf("%#o", tt.perm), func(t *testing.T) {
			dir := newDir(t)
			mustCreate(t, dir)
			path := filepath.Join(dir, keyFile)
			chmod(t, path, tt.perm)
			_, err := Load(dir)
			checkRefusal(t, "Load()", err, tt.ok, "chmod 600 "+path)
		})
	}
}

func TestLoadRefusesOtherOwner(t *testing.T) {
	dir := newDir(t)
	mustCreate(t, dir)
	// Files can't be chowned without root, so pretend to be another user.
	orig := getuid
	t.Cleanup(func() { getuid = orig })
	getuid = func() int { return orig() + 1 }
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "not owned by you") {
		t.Errorf("Load() error %v, want a refusal of a file not owned by you", err)
	}
	if _, err := readKey(filepath.Join(dir, keyFile)); err == nil || !strings.Contains(err.Error(), keyFile+" is not owned by you") {
		t.Errorf("readKey() error %v, want a refusal of a key not owned by you", err)
	}
}

func TestLoadMalformed(t *testing.T) {
	pemOf := func(typ string, der []byte, headers map[string]string) []byte {
		return pem.EncodeToMemory(&pem.Block{Type: typ, Headers: headers, Bytes: der})
	}
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, _ := x509.MarshalPKCS8PrivateKey(ec)
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	otherDER, _ := x509.MarshalPKCS8PrivateKey(other)

	tests := []struct {
		name string
		file string
		edit func(old []byte) []byte
	}{
		{"key garbage", keyFile, func([]byte) []byte { return []byte("garbage") }},
		{"key empty", keyFile, func([]byte) []byte { return nil }},
		{"key leading junk", keyFile, func(old []byte) []byte { return append([]byte("comment\n"), old...) }},
		{"key leading newline", keyFile, func(old []byte) []byte { return append([]byte("\n"), old...) }},
		{"key extra trailing newline", keyFile, func(old []byte) []byte { return append(old, '\n') }},
		{"key trailing data", keyFile, func(old []byte) []byte { return append(old, "junk"...) }},
		{"key two blocks", keyFile, func(old []byte) []byte { return append(old, old...) }},
		{"key wrong PEM type", keyFile, func(old []byte) []byte {
			b, _ := pem.Decode(old)
			return pemOf("RSA PRIVATE KEY", b.Bytes, nil)
		}},
		{"key PEM headers", keyFile, func(old []byte) []byte {
			b, _ := pem.Decode(old)
			return pemOf(pemType, b.Bytes, map[string]string{"Proc-Type": "4,ENCRYPTED"})
		}},
		{"key corrupt DER", keyFile, func([]byte) []byte { return pemOf(pemType, []byte{0x30, 0x03, 1, 2, 3}, nil) }},
		{"key not ed25519", keyFile, func([]byte) []byte { return pemOf(pemType, ecDER, nil) }},
		{"key does not match", keyFile, func([]byte) []byte { return pemOf(pemType, otherDER, nil) }},
		{"key too large", keyFile, func(old []byte) []byte { return append(old, bytes.Repeat([]byte("\n"), maxFileSize)...) }},
		{"info garbage", infoFile, func([]byte) []byte { return []byte("{") }},
		{"info too large", infoFile, func(old []byte) []byte { return append(old, bytes.Repeat([]byte(" "), maxFileSize)...) }},
		{"info bad handle", infoFile, func(old []byte) []byte { return bytes.Replace(old, []byte(`"ada"`), []byte(`"Ada"`), 1) }},
		{"info escape in name", infoFile, func(old []byte) []byte {
			return bytes.Replace(old, []byte(`"Ada Lovelace"`), []byte(`"\u001b[31mAda"`), 1)
		}},
		{"info bad public key", infoFile, func(old []byte) []byte { return bytes.Replace(old, []byte("ed25519:"), []byte("ed448:"), 1) }},
		{"info missing public key", infoFile, func([]byte) []byte { return []byte(`{"handle":"ada","name":"Ada"}`) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := newDir(t)
			id := mustCreate(t, dir)
			path := filepath.Join(dir, tt.file)
			writeFile(t, path, tt.edit(readFile(t, path)))
			_, err := Load(dir)
			if err == nil {
				t.Fatal("Load() succeeded, want an error")
			}
			assertNoKey(t, err.Error(), id)
		})
	}
	t.Run("key without final newline", func(t *testing.T) {
		dir := newDir(t)
		mustCreate(t, dir)
		path := filepath.Join(dir, keyFile)
		writeFile(t, path, bytes.TrimSuffix(readFile(t, path), []byte("\n")))
		if _, err := Load(dir); err != nil {
			t.Errorf("Load() error: %v", err)
		}
	})
	t.Run("key missing", func(t *testing.T) {
		dir := newDir(t)
		mustCreate(t, dir)
		os.Remove(filepath.Join(dir, keyFile))
		if _, err := Load(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Load() error %v, want fs.ErrNotExist", err)
		}
	})
}

// assertNoKey fails if s contains id's private key in any common encoding.
func assertNoKey(t *testing.T, s string, id Identity) {
	t.Helper()
	der, _ := x509.MarshalPKCS8PrivateKey(id.key)
	seed := id.key.Seed()
	for _, secret := range []string{
		string(seed), hex.EncodeToString(seed), base64.StdEncoding.EncodeToString(seed),
		hex.EncodeToString(id.key), base64.StdEncoding.EncodeToString(id.key),
		base64.StdEncoding.EncodeToString(der), fmt.Sprint([]byte(seed)),
	} {
		if strings.Contains(s, secret) {
			t.Fatalf("output contains the private key: %q", s)
		}
	}
}

func TestFormatHidesKey(t *testing.T) {
	id := mustCreate(t, newDir(t))
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%X", "%q", "%d"} {
		for _, arg := range []any{id, &id, []Identity{id}, struct{ ID Identity }{id}} {
			out := fmt.Sprintf(verb, arg)
			assertNoKey(t, out, id)
			if !strings.Contains(out, id.PublicKey().String()) {
				t.Errorf("Sprintf(%s, %T) = %q, want the public key", verb, arg, out)
			}
		}
	}
}

func TestValidHandle(t *testing.T) {
	for _, h := range []string{"ada", "bo", "a1", "bora-2", "x-y-z", strings.Repeat("a", 32)} {
		if err := ValidHandle(h); err != nil {
			t.Errorf("ValidHandle(%q) = %v, want nil", h, err)
		}
	}
	for _, h := range []string{
		"", "a", "1ab", "-ab", "ab-", "a--b", "Ada", "ada_x", "ada.x", "ada x", "ada\n",
		"ädä", strings.Repeat("a", 33), "../x",
	} {
		if err := ValidHandle(h); err == nil {
			t.Errorf("ValidHandle(%q) = nil, want an error", h)
		}
	}
}

func TestValidName(t *testing.T) {
	for _, n := range []string{"Ada", "Ada Lovelace", "Çağrı Öztürk", "O'Brien-Smith", strings.Repeat("ä", 64)} {
		if err := ValidName(n); err != nil {
			t.Errorf("ValidName(%q) = %v, want nil", n, err)
		}
	}
	for _, n := range []string{
		"", " ", " Ada", "Ada ", "Ada  Lovelace", "Ada\nLovelace", "Ada\t", "\x1b[31mAda", "Ada‮", "Ada​",
		"\xff", strings.Repeat("a", 65),
	} {
		if err := ValidName(n); err == nil {
			t.Errorf("ValidName(%q) = nil, want an error", n)
		}
	}
}
