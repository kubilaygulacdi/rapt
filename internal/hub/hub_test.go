package hub

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/identity"
)

func TestCheckPath(t *testing.T) {
	for _, p := range []string{
		"hub.json", "people/ada.json", "people/ada.json.sig", "people/ada.json.sig.d/bora.sig",
		"threads/2026/T-7f3k9q/001-request.v1.md", "a/.b/c", "a/git/b", "x.git",
	} {
		if err := CheckPath(p); err != nil {
			t.Errorf("CheckPath(%q) = %v, want nil", p, err)
		}
	}
	for _, p := range []string{
		"", ".", "..", "/x", "x/", "a//b", "../x", "a/../b", "a b", "a\nb", "ä.md", `a\b`, "a:b",
		".git", ".git/config", "a/.GIT/config", ".gitattributes", "x/.gitmodules", ".Gitignore", strings.Repeat("a", 4097),
	} {
		if err := CheckPath(p); err == nil {
			t.Errorf("CheckPath(%q) = nil, want an error", p)
		}
	}
}

func TestPathTakenError(t *testing.T) {
	var err error = &PathTakenError{Path: "people/ada.json"}
	var taken *PathTakenError
	if !errors.Is(err, ErrPathTaken) || !errors.As(err, &taken) || taken.Path != "people/ada.json" {
		t.Errorf("PathTakenError doesn't match ErrPathTaken or lost its path: %v", err)
	}
	if want := "hub path people/ada.json is taken"; err.Error() != want {
		t.Errorf("Error() = %q, want %q", err, want)
	}
}

// testInfo is a valid hub.json listing ada, with ada's identity.
func testInfo(t *testing.T) (Info, identity.Identity) {
	ada := testID(t, "ada")
	return Info{Rapt: 1, ID: "0123456789abcdefghij", Name: "Team", Created: time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC),
		Admins: []Admin{{Handle: "ada", PublicKey: ada.PublicKey().String()}}}, ada
}

func TestParseInfo(t *testing.T) {
	valid, ada := testInfo(t)
	b := valid.Marshal()
	got, err := ParseInfo(b)
	if err != nil || !reflect.DeepEqual(got, valid) {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	want := "{\n  \"rapt\": 1,\n  \"id\": \"0123456789abcdefghij\",\n  \"name\": \"Team\",\n  \"created\": \"2026-11-11T10:00:00Z\",\n" +
		"  \"admins\": [\n    {\n      \"handle\": \"ada\",\n      \"public_key\": \"" + ada.PublicKey().String() + "\"\n    }\n  ]\n}\n"
	if string(b) != want {
		t.Errorf("Marshal =\n%s\nwant\n%s", b, want)
	}

	with := func(f func(*Info)) string {
		in := valid
		in.Admins = slices.Clone(valid.Admins)
		f(&in)
		return string(in.Marshal())
	}
	edit := func(old, new string) string { return strings.Replace(string(b), old, new, 1) }
	compact, _ := json.Marshal(valid)
	for name, s := range map[string]string{
		"unknown field":    edit("\n}\n", ",\n  \"extra\": 1\n}\n"),
		"trailing data":    string(b) + "{}",
		"not an object":    "[]",
		"empty":            "",
		"too large":        string(b) + strings.Repeat(" ", maxInfoSize),
		"duplicate key":    edit(`  "name": "Team",`, `  "name": "Evil",`+"\n"+`  "name": "Team",`),
		"case-folded key":  edit(`"name":`, `"Name":`),
		"other spacing":    string(compact),
		"escaped letter":   edit(`"Team"`, `"T\u0065am"`),
		"no final newline": strings.TrimSuffix(string(b), "\n"),
		"version 2":        edit(`"rapt": 1`, `"rapt": 2`),
		"bad id":           edit("0123456789abcdefghij", "0123456789ABCDEFGHIJ"),
		"created +00:00":   edit("10:00:00Z", "10:00:00+00:00"),
		"created not UTC":  with(func(in *Info) { in.Created = in.Created.In(time.FixedZone("", 3600)) }),
		"control in name":  with(func(in *Info) { in.Name = "Te\x1bam" }),
		"no created":       with(func(in *Info) { in.Created = time.Time{} }),
		"no admins":        with(func(in *Info) { in.Admins = nil }),
		"bad admin":        with(func(in *Info) { in.Admins[0].Handle = "Ada" }),
		"bad admin key":    with(func(in *Info) { in.Admins[0].PublicKey = "ed25519:" + strings.Repeat("A", 43) + "=" }),
		"duplicate admin":  with(func(in *Info) { in.Admins = append(in.Admins, in.Admins[0]) }),
	} {
		if _, err := ParseInfo([]byte(s)); err == nil {
			t.Errorf("ParseInfo(%s) = nil, want an error", name)
		}
	} // A handle the check refuses never reaches the error raw, even listed
	// twice: an escape in it would act on the joining person's terminal.
	osc := with(func(in *Info) {
		in.Admins[0].Handle = "\x1b]52;c;cmFwdA==\x07"
		in.Admins = append(in.Admins, in.Admins[0])
	})
	if _, err := ParseInfo([]byte(osc)); err == nil || strings.ContainsAny(err.Error(), "\x1b\x07") {
		t.Errorf("ParseInfo(escape handle twice) = %q, want an error with no control character", err)
	}
}

// TestVerifyInfo: hub.json.sig must be an author signature of these exact
// bytes, for this hub and path, by an admin hub.json lists.
func TestVerifyInfo(t *testing.T) {
	in, ada := testInfo(t)
	eve, ada2 := testID(t, "eve"), testID(t, "ada") // ada2: another key, same handle
	b := in.Marshal()
	sign := func(id identity.Identity, hub, path string, p identity.Purpose, b []byte) []byte {
		sig, err := id.Sign(identity.Target{Hub: hub, Path: path, Purpose: p}, b)
		if err != nil {
			t.Fatal(err)
		}
		return sig
	}
	good := sign(ada, in.ID, InfoFile, identity.Author, b)
	if got, signer, err := VerifyInfo(b, good); err != nil || got.ID != in.ID || signer != in.Admins[0] {
		t.Fatalf("VerifyInfo(genesis) = %+v, %+v, %v", got, signer, err)
	}
	// With two admins, VerifyInfo names the one who signed: join confirms
	// that one, so listing someone's real key gains a forger nothing.
	two := in
	two.Admins = append(slices.Clone(in.Admins), Admin{"eve", eve.PublicKey().String()})
	tb := two.Marshal()
	for signer, id := range map[string]identity.Identity{"ada": ada, "eve": eve} {
		if _, got, err := VerifyInfo(tb, sign(id, in.ID, InfoFile, identity.Author, tb)); err != nil || got.Handle != signer {
			t.Errorf("VerifyInfo(signed by %s) names %+v, %v", signer, got, err)
		}
	}
	tampered := bytes.Replace(b, []byte(`"Team"`), []byte(`"Evil"`), 1)
	for name, c := range map[string]struct{ b, sig []byte }{
		"tampered hub.json":   {tampered, good},
		"no signature":        {b, nil},
		"by a non-admin":      {b, sign(eve, in.ID, InfoFile, identity.Author, b)},
		"by another ada key":  {b, sign(ada2, in.ID, InfoFile, identity.Author, b)},
		"countersign purpose": {b, sign(ada, in.ID, InfoFile, identity.Countersign, b)},
		"another path":        {b, sign(ada, in.ID, "people/ada/v1.json", identity.Author, b)},
		"another hub":         {b, sign(ada, "zzzzzzzzzzzzzzzzzzzz", InfoFile, identity.Author, b)},
		"signed the tampered": {tampered, sign(eve, in.ID, InfoFile, identity.Author, tampered)},
	} {
		if _, _, err := VerifyInfo(c.b, c.sig); err == nil {
			t.Errorf("VerifyInfo(%s) = nil, want an error", name)
		}
	}
}

func TestRedact(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:s3cret@example.com/team/hub.git":    "https://***@example.com/team/hub.git",
		"https://x-access-token:tok@example.com/hub":      "https://***@example.com/hub",
		"fatal: unable to access 'https://u:p@ss@h/x/'":   "fatal: unable to access 'https://***@h/x/'",
		"ssh://git@example.com/team/hub.git":              "ssh://***@example.com/team/hub.git",
		"a https://a:b@x/ and http://c:d@y/ b":            "a https://***@x/ and http://***@y/ b",
		"https://example.com/team/hub.git":                "https://example.com/team/hub.git",
		"git@example.com:team/hub.git":                    "git@example.com:team/hub.git",
		"/home/ada/hub.git":                               "/home/ada/hub.git",
		"To https://tok@example.com\n!\tHEAD:main\t[rej]": "To https://***@example.com\n!\tHEAD:main\t[rej]",
	} {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestURLHelpers(t *testing.T) {
	localHub := filepath.Join(t.TempDir(), "demo team", "Payments.git")
	for u, local := range map[string]bool{
		localHub: true, "/srv/hub.git": true, "hub.git": true, "./a:b": true, "../team/hub": true,
		"git@example.com:team/hub.git": false, "example.com:hub": false,
		"https://example.com/hub.git": false, "file:///srv/hub.git": false, "ssh://example.com/hub": false,
	} {
		if got := isLocal(u); got != local {
			t.Errorf("isLocal(%q) = %v, want %v", u, got, local)
		}
	}
	for u, secret := range map[string]bool{
		"https://ada:tok@example.com/hub.git": true, "https://tok@example.com/hub.git": true,
		"HTTPS://tok@example.com/hub.git": true, "ssh://ada:pw@example.com/hub.git": true,
		"ssh://git@example.com/hub.git": false, "https://example.com/hub.git": false, "git@example.com:hub.git": false,
		"/srv/a@b:c/hub.git": false, "https://example.com/a@b": false, "file:///srv/hub.git": false,
	} {
		if got := hasCredential(u); got != secret {
			t.Errorf("hasCredential(%q) = %v, want %v", u, got, secret)
		}
	}
	for u, want := range map[string]string{
		localHub: "Payments", "git@example.com:team/checkout.git": "checkout", "/srv/hubs/team/": "team",
		"https://example.com/org/core-hub": "core-hub", "example.com:x.git": "x", "/": "hub",
	} {
		if got := defaultName(u); got != want {
			t.Errorf("defaultName(%q) = %q, want %q", u, got, want)
		}
	}
}
