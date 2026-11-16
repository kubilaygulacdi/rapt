package cli

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegisterUser(t *testing.T) {
	home := t.TempDir()
	env := map[string]string{"RAPT_HOME": home}

	code, stdout, stderr := run(t, env, "register", "user", "--handle", "ada", "--name", " Ada Lovelace ")
	if code != exitOK || stderr != "" {
		t.Fatalf("first run: code %d, stderr %q", code, stderr)
	}
	for _, want := range []string{
		"handle       ada\n", "name         Ada Lovelace\n", "public key   ed25519:", "fingerprint  SHA256:",
		"directory    " + filepath.Join(home, "config", "identity") + "\n",
		"Created a new signing key.", "local only",
	} {
		check(t, "stdout", stdout, want)
	}
	pubLine := stdout[strings.Index(stdout, "public key"):]
	pubLine = pubLine[:strings.Index(pubLine, "\n")]

	dir := filepath.Join(home, "config", "identity")
	for path, want := range map[string]fs.FileMode{
		filepath.Join(home, "config"):       fs.ModeDir | 0o700,
		dir:                                 fs.ModeDir | 0o700,
		filepath.Join(dir, "key.pem"):       0o600,
		filepath.Join(dir, "identity.json"): 0o600,
	} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Mode() & (fs.ModeDir | fs.ModePerm); got != want {
			t.Errorf("%s mode %v, want %v", path, got, want)
		}
	}

	// stdout never carries the private key, in any common encoding.
	block, _ := pem.Decode(readFile(t, filepath.Join(dir, "key.pem")))
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	key := k.(ed25519.PrivateKey)
	for _, secret := range []string{
		string(key.Seed()), hex.EncodeToString(key.Seed()), base64.StdEncoding.EncodeToString(key.Seed()),
		hex.EncodeToString(key), base64.StdEncoding.EncodeToString(key), base64.StdEncoding.EncodeToString(block.Bytes),
	} {
		if strings.Contains(stdout, secret) {
			t.Fatalf("stdout contains the private key: %q", stdout)
		}
	}

	// A second run refuses and prints the identity that exists.
	code, stdout, stderr = run(t, env, "register", "user", "--handle", "bora", "--name", "Bora")
	if code != exitError {
		t.Errorf("second run: code %d, want %d", code, exitError)
	}
	check(t, "stderr", stderr, "rapt register user: an identity already exists in "+dir+"; rapt never replaces it\n")
	check(t, "stdout", stdout, "handle       ada\n")
	check(t, "stdout", stdout, pubLine)
}

func TestRegisterUserUsage(t *testing.T) {
	env := map[string]string{"RAPT_HOME": t.TempDir()}
	tests := []struct {
		name       string
		args       []string
		env        map[string]string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{name: "group alone", args: []string{"register"}, wantCode: exitUsage, wantStderr: "Usage: rapt register <command>"},
		{name: "help register", args: []string{"help", "register"}, wantCode: exitOK, wantStdout: "user     Create your identity"},
		{name: "help register user", args: []string{"help", "register", "user"}, wantCode: exitOK, wantStdout: "-handle string"},
		{name: "no flags", args: []string{"register", "user"}, wantCode: exitUsage, wantStderr: "--handle and --name are required"},
		{name: "no name", args: []string{"register", "user", "--handle", "ada"}, wantCode: exitUsage, wantStderr: "--handle and --name are required"},
		{name: "blank name", args: []string{"register", "user", "--handle", "ada", "--name", "  "}, wantCode: exitUsage, wantStderr: "--handle and --name are required"},
		{name: "bad handle", args: []string{"register", "user", "--handle", "Ada", "--name", "Ada"}, wantCode: exitUsage, wantStderr: `invalid handle "Ada"`},
		{name: "escape in name", args: []string{"register", "user", "--handle", "ada", "--name", "\x1b[2JAda"}, wantCode: exitUsage, wantStderr: "control or non-printing"},
		{name: "extra argument", args: []string{"register", "user", "--handle", "ada", "--name", "Ada", "x"}, wantCode: exitUsage, wantStderr: `unexpected argument "x"`},
		{name: "relative RAPT_HOME", args: []string{"register", "user", "--handle", "ada", "--name", "Ada"}, env: map[string]string{"RAPT_HOME": "rel"}, wantCode: exitError, wantStderr: "RAPT_HOME must be an absolute path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := env
			if tt.env != nil {
				e = tt.env
			}
			code, stdout, stderr := run(t, e, tt.args...)
			if code != tt.wantCode {
				t.Errorf("exit code %d, want %d (stderr %q)", code, tt.wantCode, stderr)
			}
			check(t, "stdout", stdout, tt.wantStdout)
			check(t, "stderr", stderr, tt.wantStderr)
		})
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
