package hub

import (
	"errors"
	"strings"
	"testing"
	"time"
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

func TestParseInfo(t *testing.T) {
	valid := Info{Poke: 1, ID: "0123456789abcdefghij", Name: "Team", Admins: []string{"ada", "bora"},
		Created: time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)}
	got, err := ParseInfo(valid.Marshal())
	if err != nil || got.ID != valid.ID || got.Name != valid.Name || !got.Created.Equal(valid.Created) ||
		strings.Join(got.Admins, ",") != "ada,bora" {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	if want := `"created": "2026-11-11T10:00:00Z"`; !strings.Contains(string(valid.Marshal()), want) {
		t.Errorf("Marshal = %s, want it to contain %s", valid.Marshal(), want)
	}

	good := `"poke":1,"id":"0123456789abcdef","name":"Team","admins":["ada"],"created":"2026-11-11T10:00:00Z"`
	if _, err := ParseInfo([]byte("{" + good + "}\n")); err != nil {
		t.Fatalf("ParseInfo(good) = %v", err)
	}
	for name, b := range map[string]string{
		"unknown field":   `{` + good + `,"extra":1}`,
		"trailing data":   `{` + good + `}{}`,
		"not an object":   `[]`,
		"empty":           ``,
		"too large":       `{` + good + `,"name":"` + strings.Repeat("x", maxInfoSize) + `"}`,
		"version 2":       strings.Replace(`{`+good+`}`, `"poke":1`, `"poke":2`, 1),
		"bad id":          strings.Replace(`{`+good+`}`, `0123456789abcdef`, `0123456789ABCDEF`, 1),
		"control in name": strings.Replace(`{`+good+`}`, `"Team"`, `"Te\u001bam"`, 1),
		"no admins":       strings.Replace(`{`+good+`}`, `["ada"]`, `[]`, 1),
		"bad admin":       strings.Replace(`{`+good+`}`, `["ada"]`, `["Ada"]`, 1),
		"duplicate admin": strings.Replace(`{`+good+`}`, `["ada"]`, `["ada","ada"]`, 1),
		"no created":      strings.Replace(`{`+good+`}`, `,"created":"2026-11-11T10:00:00Z"`, ``, 1),
	} {
		if _, err := ParseInfo([]byte(b)); err == nil {
			t.Errorf("ParseInfo(%s) = nil, want an error", name)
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
	for u, local := range map[string]bool{
		"/srv/hub.git": true, "hub.git": true, "./a:b": true, "../team/hub": true,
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
		"git@example.com:team/checkout.git": "checkout", "/srv/hubs/team/": "team",
		"https://example.com/org/core-hub": "core-hub", "example.com:x.git": "x", "/": "hub",
	} {
		if got := defaultName(u); got != want {
			t.Errorf("defaultName(%q) = %q, want %q", u, got, want)
		}
	}
}
