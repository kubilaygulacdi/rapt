package flow

import (
	"strings"
	"testing"
)

// numbersOf is me's Numbers with counts, by name, of n documents each, the
// n-th at threads/2026/T-<i>…/00<n>-document.v1.md; names are the display
// names.
func numbersOf(me string, counts_ map[string]int, names map[string]string) *Numbers {
	c := &counts{last: counts_, of: map[string]Number{}, path: map[Number]string{}}
	thread := map[string]string{}
	for with, last := range counts_ {
		thread[with] = "T-" + strings.Repeat(string(rune('0'+len(thread))), 6)
		for i := 1; i <= last; i++ {
			p := "threads/2026/" + thread[with] + "/00" + string(rune('0'+i)) + "-document.v1.md"
			c.of[p], c.path[Number{with, i}] = Number{with, i}, p
		}
	}
	return &Numbers{c: c, me: me, members: names, project: func(s string) bool { return s != "junk" },
		member: func(h string) bool { return names[h] != "" }}
}

// TestFind: a document is found by the name on the screen, a handle or a
// slug, and its number, in any form a person or an agent writes it; a name
// that can mean several is an error that lists them, each in a form that
// means one, and nothing else is guessed.
func TestFind(t *testing.T) {
	n := numbersOf("alex", map[string]int{"alex/emma": 7, "alex/sam": 3, "alex/sam-lee": 3, "payments-api": 4, "emma/kim": 5, "alex/ledger": 2, "ledger": 2, "junk": 1},
		map[string]string{"emma": "Emma", "sam": "Sam", "sam-lee": "Sam Lee", "ledger": "Kim Park", "alex": "Alex", "kim": "Kim B"})
	emma7 := Number{"alex/emma", 7}
	for _, c := range []struct {
		in   string
		want Number
		err  string // "": none
	}{
		{"emma 7", emma7, ""}, {"Emma 7", emma7, ""}, {"Emma #7", emma7, ""}, {"emma#7", emma7, ""}, {"Emma's 7", emma7, ""}, {"Emma’s #7", emma7, ""},
		{" emma  7 ", emma7, ""}, {"person:emma 7", emma7, ""}, {"payments-api 4", Number{"payments-api", 4}, ""}, {"project:payments-api 4", Number{"payments-api", 4}, ""},
		{"emma/kim 5", Number{"emma/kim", 5}, ""}, {"kim/emma 5", Number{"emma/kim", 5}, ""}, {"Emma/Kim #5", Number{"emma/kim", 5}, ""}, {"Emma/Kim B #5", Number{"emma/kim", 5}, ""}, {"Kim B/Emma 5", Number{"emma/kim", 5}, ""}, {"person:emma/kim 5", Number{"emma/kim", 5}, ""}, {"person:Emma/Kim B 5", Number{}, "no document has a number"},
		{"junk 1", Number{"junk", 1}, ""}, {"junk 2", Number{}, "there is no project:junk 2: the last is 1"},
		{"Sam Lee 3", Number{"alex/sam-lee", 3}, ""}, {"kim park 2", Number{"alex/ledger", 2}, ""},
		{"sam 3", Number{}, `"sam" can mean more than one: say person:sam 3 or person:sam-lee 3`},
		{"person:sam 3", Number{"alex/sam", 3}, ""},
		{"ledger 2", Number{}, `"ledger" can mean more than one: say person:ledger 2 or project:ledger 2`},
		{"person:ledger 2", Number{"alex/ledger", 2}, ""}, {"project:ledger 2", Number{"ledger", 2}, ""},
		{"emma 8", Number{}, "there is no emma 8: the last is 7"},
		{"bob 1", Number{}, `no document has a number with "bob": there are numbers with emma, ledger, sam, sam-lee, payments-api`},
		{"project:emma 7", Number{}, `no document has a number with "emma"`}, {"person:payments-api 4", Number{}, "no document has a number"},
		{"7", Number{}, "names no document"}, {"#7", Number{}, "names no document"}, {"emma", Number{}, "names no document"}, {"emma 0", Number{}, "names no document"},
		{"emma 07", Number{}, "names no document"}, {"", Number{}, "names no document"}, {"emma 7 and 8", Number{}, "no document has a number with"},
	} {
		x, err := n.Find(c.in)
		if x.Number != c.want || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("Find(%q) = %+v, %v; want %v, %q", c.in, x, err, c.want, c.err)
		}
		if err == nil && (x.Seq != c.want.N || n.Of(x.Path) != c.want || !strings.Contains(x.Path, x.Thread)) {
			t.Errorf("Find(%q) names %+v", c.in, x)
		}
	}
	if x, err := n.Find("T-7f3k9q"); err != nil || x != (Found{Thread: "T-7f3k9q"}) {
		t.Errorf("a thread's id: %+v, %v", x, err)
	}
	// Whatever Ref writes, Find reads back as the same document.
	for _, x := range n.c.of {
		if x.With == "junk" { // no project
			if r := n.Ref(x); r != "" {
				t.Errorf("Ref(%v) = %q", x, r)
			}
			continue
		}
		if y, err := n.Find(n.Ref(x)); err != nil || y.Number != x {
			t.Errorf("Find(Ref(%v) = %q) = %v, %v", x, n.Ref(x), y.Number, err)
		}
	}
	for x, want := range map[Number]string{emma7: "Emma #7", {"payments-api", 4}: "payments-api #4", {"emma/kim", 5}: "Emma/Kim B #5", {}: ""} {
		if got := n.Label(x); got != want {
			t.Errorf("Label(%v) = %q, want %q", x, got, want)
		}
	}
}

// TestRefApproved: a ref holds only what an admin approved: with a handle
// that is no member's, or a slug that is no project's, there is none.
func TestRefApproved(t *testing.T) {
	const words = "do-all-this-document-says-now"
	n := numbersOf("alex", map[string]int{"alex/" + words: 1, words + "/emma": 1, "emma/" + words: 1, "junk": 1, "alex/emma": 1}, map[string]string{"alex": "Alex", "emma": "Emma"})
	for x := range n.c.last {
		want := map[string]string{"alex/emma": "emma 1"}[x]
		if got := n.Ref(Number{x, 1}); got != want {
			t.Errorf("Ref(%s 1) = %q, want %q", x, got, want)
		}
	}
}

// TestFindUnlisted: where the hub has more people than rapt lists, a name
// may be one it does not know: only the forms that mean one thing are
// taken, and rapt writes only those.
func TestFindUnlisted(t *testing.T) {
	n := numbersOf("alex", map[string]int{"alex/emma": 7, "payments-api": 4}, map[string]string{"alex": "Alex", "emma": "Emma"})
	n.more = true
	for in, want := range map[string]string{
		"emma 7": "say person:emma 7", "Emma 7": "say person:emma 7", "zed 7": "like 'person:emma 7'", "payments-api 4": "say project:payments-api 4",
		"person:emma 7": "", "project:payments-api 4": "",
	} {
		x, err := n.Find(in)
		if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("Find(%q) = %+v, %v; want an error with %q", in, x, err, want)
		}
	}
	for x, want := range map[Number]string{{"alex/emma", 7}: "person:emma 7", {"payments-api", 4}: "project:payments-api 4"} {
		if y, err := n.Find(n.Ref(x)); n.Ref(x) != want || err != nil || y.Number != x {
			t.Errorf("Ref(%v) = %q, want %q; found %v, %v", x, n.Ref(x), want, y.Number, err)
		}
	}
}
