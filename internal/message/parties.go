package message

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
)

// refRe is a document's number as rapt writes it for typing: "emma 7",
// "person:emma 7", "payments-api 4", "alex/emma 7".
var refRe = regexp.MustCompile(`^(?:(?:person|project):)?([a-z0-9-]+)(?:/([a-z0-9-]+))? [1-9][0-9]{0,8}$`)

// ValidRef reports whether s is a document's number as rapt writes it: only
// a handle or a slug, or two handles, and the number, never text a member
// chose.
func ValidRef(s string) bool {
	m := refRe.FindStringSubmatch(s)
	return m != nil && ValidSlug(m[1]) && (m[2] == "" || validHandle(m[1]) && validHandle(m[2]) && !strings.HasPrefix(s, "project:"))
}

var (
	fromLine = regexp.MustCompile(`^from: ("?)([a-z0-9-]+)("?)$`)
	toLine   = regexp.MustCompile(`^to: \{ project: ("?)([a-z0-9-]+)("?), owners: \[([a-z0-9", -]+)\] \}$`)
)

// Parties reads from file, a message's bytes, only who it is between: its
// sender, its project and that project's owners when it was sent, from the
// "from" and "to" lines as Render writes them. ok is false if either is not
// so. It checks nothing else: not the schema version, so it reads a newer
// rapt's file the same, nor any signature.
//
// Every rapt on a hub must get the same from the same bytes, for good: the
// numbers documents have depend on it (docs/design.md §6). Never change what
// it accepts, and keep those two lines as they are in a newer schema.
func Parties(file []byte) (from, project string, owners []string, ok bool) {
	front, _, closed := bytes.Cut(file, []byte("\n---\n"))
	if len(file) > PartiesSize || !closed || !bytes.HasPrefix(front, []byte("---\n")) {
		return "", "", nil, false
	}
	for line := range strings.SplitSeq(string(front), "\n") {
		if m := fromLine.FindStringSubmatch(line); m != nil && from == "" && m[1] == m[3] {
			from = m[2]
		}
		if m := toLine.FindStringSubmatch(line); m != nil && project == "" && m[1] == m[3] {
			project = m[2]
			for o := range strings.SplitSeq(m[4], ", ") {
				if len(o) > 2 && o[0] == '"' && o[len(o)-1] == '"' {
					o = o[1 : len(o)-1]
				}
				if !validHandle(o) || slices.Contains(owners, o) {
					return "", "", nil, false
				}
				owners = append(owners, o)
			}
		}
	}
	if !validHandle(from) || !ValidSlug(project) {
		return "", "", nil, false
	}
	return from, project, owners, true
}

// PartiesSize is the largest file Parties reads: MaxSize today, a constant
// of its own as Parties never changes.
const PartiesSize = 256 << 10
