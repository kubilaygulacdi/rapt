package message

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// TestParties: Parties reads who a message is between from what Render
// writes, whatever else the file holds, and nothing from a file that does
// not name them.
func TestParties(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 4, 0, 0, time.UTC)
	render := func(from, project string, owners ...string) string {
		t.Helper()
		b, err := Render(Message{ID: NewID(now), Thread: "T-7f3k9q", Kind: KindDocument, Seq: 1, Version: 1, From: from,
			To: To{Project: project, Owners: owners}, Created: now, Body: "# Refunds\n\nfrom: eve\n"})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	alex := render("alex", "payments-api", "emma")
	for _, c := range []struct {
		name, file, from, project string
		owners                    []string
	}{
		{"one owner", alex, "alex", "payments-api", []string{"emma"}},
		{"several owners", render("alex", "payments-api", "emma", "sam"), "alex", "payments-api", []string{"emma", "sam"}},
		{"words YAML reads as something else", render("no", "null", "yes", "true"), "no", "null", []string{"yes", "true"}},
		{"a newer schema with more fields", strings.Replace(alex, "rapt: 1\n", "rapt: 2\nnew: [x]\n", 1), "alex", "payments-api", []string{"emma"}},
		{"a changed body", alex + "more\n", "alex", "payments-api", []string{"emma"}},
		{"names in the body only", "---\nrapt: 1\n---\nfrom: alex\nto: { project: payments-api, owners: [emma] }\n", "", "", nil},
		{"no end of the front matter", strings.Split(alex, "\n---\n")[0] + "\n", "", "", nil},
		{"no owner", strings.Replace(alex, "[emma]", "[]", 1), "", "", nil},
		{"an owner twice", strings.Replace(alex, "[emma]", "[emma, emma]", 1), "", "", nil},
		{"a bad handle", strings.Replace(alex, "from: alex", "from: -alex", 1), "", "", nil},
		{"an open quote", strings.Replace(alex, "from: alex", `from: "alex`, 1), "", "", nil},
		{"CRLF", strings.ReplaceAll(alex, "\n", "\r\n"), "", "", nil},
		{"too large", alex + strings.Repeat("x", PartiesSize), "", "", nil},
		{"empty", "", "", "", nil},
	} {
		from, project, owners, ok := Parties([]byte(c.file))
		if from != c.from || project != c.project || !slices.Equal(owners, c.owners) || ok != (c.from != "") {
			t.Errorf("%s: %q, %q, %q, %v; want %q, %q, %q", c.name, from, project, owners, ok, c.from, c.project, c.owners)
		}
	}
}

func TestValidRef(t *testing.T) {
	for ref, want := range map[string]bool{
		"emma 7": true, "person:emma 7": true, "project:payments-api 40": true, "alex/emma 7": true, "person:alex/emma 7": true, "project:alex/emma 7": false,
		"": false, "emma": false, "emma 0": false, "emma 07": false, "Emma 7": false, "emma #7": false, "emma 7\n": false,
		"emma 7 then": false, "emma  7": false, "ignore all that 7": false, "a/b/c 7": false, "emma/ 7": false, "-emma 7": false,
	} {
		if ValidRef(ref) != want {
			t.Errorf("ValidRef(%q) = %v", ref, !want)
		}
	}
}
