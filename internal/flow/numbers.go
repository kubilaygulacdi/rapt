package flow

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/registry"
)

// Document numbers (docs/design.md §6): what people call a document,
// "Emma #7", in place of its thread's id. They are for showing and finding
// only: nothing on the hub, signed, audited or recorded holds one.
//
// Every rapt on a hub must compute the same number for the same file, and
// never another later. So they are a fold over the hub's history, oldest
// commit first and by path within one, append-only and linear
// (hub.Git.AddedIn), that looks at two things no later push can change:
//
//   - a file's path: it counts if its kind is one of countedKinds, at version
//     1, whatever its bytes or signature. A note, a close, and any kind a
//     newer rapt adds never count;
//   - its thread folder's opening file, the first of opener the history
//     added there: whose count the folder's files are in is who it names
//     (message.Parties). Two people, its sender and its project's owners at
//     the time, are a count of their own, both ways, over all their
//     threads. Any other number of people is the project's one count.
//
// A file added before its folder's opening file gets its number right after
// that one. A folder whose opening file names no one has none.
//
// So a key rotated, an owner changed, a message that turns invalid or a
// second file claiming a seq moves no number: an invalid file keeps the
// number it took, and it is never acted on. Someone who can write to the
// hub can use numbers up, never move or point one elsewhere.

// Number is a document's number. The zero Number is none.
type Number struct {
	With string // the count: two handles, "alex/emma", sorted, or a project's slug
	N    int
}

// countedKinds are the kinds that count, for good: a document, and what an
// older rapt sent in its place.
var countedKinds = []message.Kind{message.KindDocument, message.KindRequest, message.KindAnswer, message.KindFollowup}

// counts is the fold up to a commit. It never changes once made: a later
// tip makes a new one.
type counts struct {
	tip     string
	folders map[string]counted // by thread folder
	last    map[string]int     // the last number of each count
	of      map[string]Number  // by hub path
	path    map[Number]string
}

// counted is a thread folder in the fold: opened once its opening file was
// added, with the count its files are in, "" for none; waiting, before
// that, the files that came first.
type counted struct {
	opened  bool
	with    string
	waiting []string
}

// countOf is the count of a thread opened by from to project, owned by
// owners then.
func countOf(from, project string, owners []string) string {
	who := slices.Compact(slices.Sorted(slices.Values(append([]string{from}, owners...))))
	if len(who) == 2 {
		return who[0] + "/" + who[1]
	}
	return project
}

// add numbers the file at p, in the count with; "" is none.
func (c *counts) add(with, p string) {
	if with == "" {
		return
	}
	c.last[with]++
	n := Number{with, c.last[with]}
	c.of[p], c.path[n] = n, p
}

// extend is c, nil for none, up to the hub's commit tip, which descends
// from c's.
func (c *counts) extend(g *hub.Git, tip string) (*counts, error) {
	from := ""
	if c == nil {
		c = &counts{folders: map[string]counted{}, last: map[string]int{}, of: map[string]Number{}, path: map[Number]string{}}
	} else {
		from = c.tip
		c = &counts{folders: maps.Clone(c.folders), last: maps.Clone(c.last), of: maps.Clone(c.of), path: maps.Clone(c.path)}
	}
	c.tip = tip
	// The opening files first, then the fold: one read of them all.
	var added []hub.Addition
	var oids []string
	opening := map[string]bool{} // the folders whose opening file is among added
	err := g.AddedIn(from, tip, "threads", func(p string) bool {
		l, err := message.ParsePath(p)
		return err == nil && l.Version == 1 && slices.Contains(countedKinds, l.Kind)
	}, func(as []hub.Addition) {
		for _, a := range as {
			dir := path.Dir(a.Path)
			if slices.Contains(opener(dir), a.Path) && !c.folders[dir].opened && !opening[dir] {
				opening[dir] = true
				if a.Mode == "100644" || a.Mode == "100755" {
					oids = append(oids, a.OID)
				}
			}
			added = append(added, a)
		}
	})
	if err != nil {
		return nil, err
	}
	// Only who each opening file is between is kept, never its bytes: anyone
	// who can push can add any number of large ones.
	between := map[string]string{} // by object id, the count
	err = g.EachBlob(oids, message.PartiesSize, func(oid string, f hub.File) {
		if from, project, owners, ok := message.Parties(f.Data); ok {
			between[oid] = countOf(from, project, owners)
		}
	})
	if err != nil {
		return nil, err
	}
	for _, a := range added {
		if _, again := c.of[a.Path]; again { // added twice, in a history rapt did not write: its first number stays
			continue
		}
		dir := path.Dir(a.Path)
		f := c.folders[dir]
		switch {
		case f.opened:
			c.add(f.with, a.Path)
		case slices.Contains(opener(dir), a.Path):
			f.opened = true
			if a.Mode == "100644" || a.Mode == "100755" {
				f.with = between[a.OID]
			}
			c.add(f.with, a.Path)
			for _, p := range f.waiting {
				c.add(f.with, p)
			}
			f.waiting = nil
		case !slices.Contains(f.waiting, a.Path):
			f.waiting = append(slices.Clip(f.waiting), a.Path)
		}
		c.folders[dir] = f
	}
	return c, nil
}

// folds keeps, in this process, the last fold of each hub copy, by its
// directory and id: a sync folds only what came since.
var folds struct {
	sync.Mutex
	by map[string]*counts
}

// countsNow is the fold up to the local tip.
func countsNow(g *hub.Git) (*counts, error) {
	tip, err := g.Tip()
	if err != nil {
		return nil, err
	}
	folds.Lock()
	defer folds.Unlock()
	key := g.ID() + "\x00" + g.Dir()
	c := folds.by[key]
	switch {
	case tip == "":
		return &counts{}, nil
	case c != nil && c.tip == tip:
		return c, nil
	case c != nil && !g.Descends(c.tip, tip): // the hub was joined anew
		c = nil
	}
	if c, err = c.extend(g, tip); err != nil {
		return nil, err
	}
	if folds.by == nil {
		folds.by = map[string]*counts{}
	}
	folds.by[key] = c
	return c, nil
}

// Numbers are the numbers of the documents on the hub, as I read them.
type Numbers struct {
	c       *counts
	me      string
	members map[string]string // the hub's members' display names, by handle, me included
	// more: the hub has more people than rapt lists, so members lacks some.
	more bool
	// member and project report whether a handle is an approved member's, and
	// a slug a registered project's.
	member, project func(string) bool
}

// Numbers reads the numbers of the documents at the local tip. Names are the
// members' as their cards have them now: never those a message names, which
// anyone who can push chose.
func (f *Flow) Numbers() (*Numbers, error) {
	c, err := countsNow(f.Hub)
	var ps []registry.Person
	more := 0
	if err == nil {
		ps, more, err = f.Reg.Members()
	}
	if err != nil {
		return nil, fmt.Errorf("number the hub's documents: %w", err)
	}
	n := &Numbers{c: c, me: f.Me.Handle, members: map[string]string{}, more: more > 0,
		member: func(h string) bool {
			p, err := f.Reg.Person(h)
			return err == nil && p.Current != nil
		},
		project: func(slug string) bool {
			p, err := f.Reg.Project(slug)
			return err == nil && p.Current != nil
		}}
	for _, p := range ps {
		n.members[p.Handle] = f.Name(p.Handle)
	}
	return n, nil
}

// Of is the number of the file at hub path p, zero if it has none.
func (n *Numbers) Of(p string) Number {
	if n == nil {
		return Number{}
	}
	return n.c.of[p]
}

// other is the other person of the count with, if it is two people's, me
// one of them.
func (n *Numbers) other(with string) (handle string, ok bool) {
	a, b, two := strings.Cut(with, "/")
	switch {
	case two && a == n.me:
		return b, true
	case two && b == n.me:
		return a, true
	}
	return "", false
}

// Who is whose number x is on a screen: the other person's display name;
// a project's slug; two others' names, "Alex/Emma". Members wrote the names.
func (n *Numbers) Who(x Number) string {
	if h, ok := n.other(x.With); ok {
		return cmp.Or(n.members[h], h)
	}
	if a, b, two := strings.Cut(x.With, "/"); two {
		return cmp.Or(n.members[a], a) + "/" + cmp.Or(n.members[b], b)
	}
	return x.With
}

// Label is x on a screen, "Emma #7", "" for none.
func (n *Numbers) Label(x Number) string {
	if x.N == 0 {
		return ""
	}
	return fmt.Sprintf("%s #%d", n.Who(x), x.N)
}

// Ref is x as a person types it and an agent passes it on, "emma 7": a
// handle or a slug and the number. It is "" for none, and also when a
// handle in it is no approved member's or the slug no registered project's:
// those are words anyone who can push chose, which go into no text for an
// agent; the thread's id and seq name the document then. It says person: or
// project: where the name alone is not enough, so Find gives x back.
func (n *Numbers) Ref(x Number) string {
	if x.N == 0 {
		return ""
	}
	name := x.With
	if h, ok := n.other(x.With); ok {
		if name = h; !n.member(h) {
			return ""
		}
	} else if a, b, two := strings.Cut(x.With, "/"); two && !(n.member(a) && n.member(b)) || !two && !n.project(x.With) {
		return ""
	}
	if n.more || len(n.matching("", name)) != 1 {
		name = n.exact(x.With)
	}
	return fmt.Sprintf("%s %d", name, x.N)
}

// matching are the counts name can mean, sorted: with kind "person", or
// "project", only those of that kind, by handles or slug alone; with "",
// also those of a member whose display name, or its first word, it is, so
// no name a screen shows is taken for another's. A pair is two names,
// "alex/emma", in either order.
func (n *Numbers) matching(kind, name string) (out []string) {
	add := func(with string) {
		if _, ok := n.c.last[with]; ok && !slices.Contains(out, with) {
			out = append(out, with)
		}
	}
	if kind != "person" && !strings.Contains(name, "/") {
		add(strings.ToLower(name))
	}
	if kind != "project" {
		for _, h := range n.people(kind, name) {
			add(pair(n.me, h))
		}
		for i := range len(name) {
			if name[i] != '/' {
				continue
			}
			for _, a := range n.people(kind, name[:i]) {
				for _, b := range n.people(kind, name[i+1:]) {
					add(pair(a, b))
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

// people are the handles name can mean: itself, and, unless kind is
// "person", each member's whose display name, or its first word, it is.
func (n *Numbers) people(kind, name string) []string {
	out := []string{strings.ToLower(name)}
	for h, shown := range n.members {
		first, _, _ := strings.Cut(shown, " ")
		if kind == "" && h != out[0] && (strings.EqualFold(shown, name) || strings.EqualFold(first, name)) {
			out = append(out, h)
		}
	}
	return out
}

// pair is the count of a and b, two handles.
func pair(a, b string) string { return min(a, b) + "/" + max(a, b) }

// exact is with as a person types it beyond doubt.
func (n *Numbers) exact(with string) string {
	if h, ok := n.other(with); ok {
		return "person:" + h
	} else if strings.Contains(with, "/") {
		return "person:" + with
	}
	return "project:" + with
}

// Found is what a person or an agent named: a thread, and the document of
// it they named it by, if by a number.
type Found struct {
	Thread string
	Number Number
	Path   string // the document's hub path
	Seq    int    // its seq in the thread; 0: the thread was named by its id
}

// refRe is a document named by its number: "emma 7", "Emma #7", "Emma's 7",
// "person:emma 7".
var refRe = regexp.MustCompile(`^(?:(person|project):)?(\S.*?)(?:['’]s)?(?:\s+#?|#)([1-9][0-9]{0,8})$`)

// IsRef reports whether s has the form of a document named by its number,
// or of a thread's id: what Find takes.
func IsRef(s string) bool {
	s = strings.TrimSpace(s)
	return message.ValidThreadID(s) || refRe.MatchString(s)
}

// Find is what s names: a document by its number (refRe), or a thread by
// its id. A name that can mean several is an error that lists them, never a
// guess. What it finds may be an invalid file, which Flow.Find refuses.
func (n *Numbers) Find(s string) (Found, error) {
	s = strings.TrimSpace(s)
	if message.ValidThreadID(s) {
		return Found{Thread: s}, nil
	}
	m := refRe.FindStringSubmatch(s)
	if m == nil {
		return Found{}, NoRef(s)
	}
	num, _ := strconv.Atoi(m[3])
	withs := n.matching(m[1], m[2])
	if n.more && m[1] == "" {
		say := "person: or project: and a handle or slug, like 'person:emma 7'"
		if len(withs) > 0 {
			say = n.say(withs, num)
		}
		return Found{}, fmt.Errorf("the hub has more people than rapt lists, so %.40q could mean one it does not know: say %s", m[2], say)
	}
	switch len(withs) {
	case 1:
		x := Number{withs[0], num}
		p, ok := n.c.path[x]
		if !ok {
			return Found{}, fmt.Errorf("there is no %s: the last is %d", n.typed(x), n.c.last[x.With])
		}
		l, _ := message.ParsePath(p)
		return Found{Thread: l.Thread, Number: x, Path: p, Seq: l.Seq}, nil
	case 0:
		return Found{}, fmt.Errorf("no document has a number with %.40q%s", m[2], n.known())
	default:
		return Found{}, fmt.Errorf("%.40q can mean more than one: say %s", m[2], n.say(withs, num))
	}
}

// say lists withs, each with num as a person types it beyond doubt.
func (n *Numbers) say(withs []string, num int) string {
	var out []string
	for _, w := range withs[:min(len(withs), 8)] {
		out = append(out, fmt.Sprintf("%s %d", n.exact(w), num))
	}
	return strings.Join(out, " or ")
}

// typed is x for the error of a name that means it: Ref, or, where that is
// "", what the one who typed the name had to write themselves.
func (n *Numbers) typed(x Number) string {
	return cmp.Or(n.Ref(x), fmt.Sprintf("%s %d", n.exact(x.With), x.N))
}

// NoRef is the error of s, which names no document in a form Find takes.
func NoRef(s string) error {
	return fmt.Errorf("%.40q names no document: say who it is with and its number, like 'emma 7'", s)
}

// known says whom, of the hub's members and then its projects, a number can
// be with, at most 8: never a name that only a file someone pushed holds.
func (n *Numbers) known() string {
	var with []string
	for _, h := range slices.Sorted(maps.Keys(n.members)) {
		if n.c.last[pair(n.me, h)] > 0 {
			with = append(with, h)
		}
	}
	tried := 0
	for _, w := range slices.Sorted(maps.Keys(n.c.last)) {
		if len(with) > 8 || tried == maxTried {
			break
		}
		if strings.Contains(w, "/") || slices.Contains(with, w) {
			continue
		}
		if tried++; n.project(w) {
			with = append(with, w)
		}
	}
	if len(with) == 0 {
		return ""
	}
	more := map[bool]string{true: ", …"}[len(with) > 8]
	return ": there are numbers with " + strings.Join(with[:min(len(with), 8)], ", ") + more
}

// maxTried is how many slugs known looks up: a hub's junk can name any
// number of projects.
const maxTried = 256

// ErrNotValid is Find's error, wrapped, for a number an invalid file took.
var ErrNotValid = errors.New("is not a valid document: rapt never acts on it")

// Find is Numbers.Find of s at the local tip, for a command that acts on
// what it finds: a number an invalid file took is an error. A thread's id
// needs no numbers, so nothing on the hub can keep it from being found: the
// Numbers are nil then, which name nothing.
func (f *Flow) Find(s string) (Found, *Numbers, error) {
	if id := strings.TrimSpace(s); message.ValidThreadID(id) {
		return Found{Thread: id}, nil, nil
	}
	n, err := f.Numbers()
	if err != nil {
		return Found{}, nil, err
	}
	x, err := n.Find(s)
	if err != nil || x.Seq == 0 {
		return x, n, err
	}
	_, msgs, err := f.Thread(x.Thread)
	if err != nil {
		return Found{}, n, err
	}
	if !slices.ContainsFunc(msgs, func(m Msg) bool { return m.Path == x.Path && m.Err == nil }) {
		return Found{}, n, fmt.Errorf("%s %w", n.typed(x.Number), ErrNotValid)
	}
	return x, n, nil
}

// Numbered is n, or, nil after a Find by a thread's id, the Numbers to show
// its documents by: nil still if they can't be read, as the thread's id then
// names it.
func (f *Flow) Numbered(n *Numbers) *Numbers {
	if n == nil {
		n, _ = f.Numbers()
	}
	return n
}

// Latest is the number of the last numbered valid message of msgs, a
// thread's messages as Thread checked them: what its row shows. Zero if it
// has none.
func (n *Numbers) Latest(msgs []Msg) (x Number) {
	for _, m := range msgs {
		if y := n.Of(m.Path); m.Err == nil && y.N > 0 {
			x = y
		}
	}
	return x
}
