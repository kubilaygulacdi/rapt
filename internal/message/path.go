package message

import (
	"fmt"
	"regexp"
	"strconv"
)

// Location is where a message version lives in the hub:
// threads/<yyyy>/<thread>/<seq>-<kind>.v<version>.md, under the year the
// thread started, with seq padded to three digits.
type Location struct {
	Year    int
	Thread  string
	Seq     int
	Kind    Kind
	Version int
}

// LocationOf returns where m lives, in a thread started in year.
func LocationOf(year int, m Message) Location {
	return Location{Year: year, Thread: m.Thread, Seq: m.Seq, Kind: m.Kind, Version: m.Version}
}

// Path returns the hub path, such as threads/2026/T-7f3k9q/001-request.v1.md.
func (l Location) Path() string {
	return fmt.Sprintf("threads/%04d/%s/%03d-%s.v%d.md", l.Year, l.Thread, l.Seq, l.Kind, l.Version)
}

// SigPath returns the hub path of the message's detached signature.
func (l Location) SigPath() string { return l.Path() + ".sig" }

var pathRe = regexp.MustCompile(`^threads/([0-9]{4})/([^/]+)/([0-9]+)-([a-z]+)\.v([0-9]+)\.md$`)

// ParsePath parses a hub path as Location.Path writes it. Anything else, such
// as an unpadded seq, is an error. A path that is one but for its kind,
// which this rapt does not know, is an error wrapping ErrNewer, returned
// with its Location: its seq is claimed all the same.
func ParsePath(p string) (Location, error) {
	if sm := pathRe.FindStringSubmatch(p); sm != nil {
		year, _ := strconv.Atoi(sm[1])
		seq, err1 := strconv.Atoi(sm[3])
		version, err2 := strconv.Atoi(sm[5])
		l := Location{Year: year, Thread: sm[2], Seq: seq, Kind: Kind(sm[4]), Version: version}
		_, known := kindRules[l.Kind]
		if err1 == nil && err2 == nil && seq >= 1 && version >= 1 && ValidThreadID(l.Thread) && l.Path() == p {
			if !known {
				return l, fmt.Errorf("its kind %q is unknown: %w", l.Kind, ErrNewer)
			}
			return l, nil
		}
	}
	return Location{}, fmt.Errorf("%q is not a message path like threads/2026/T-7f3k9q/001-request.v1.md", p)
}

// ParseFile parses the message stored at hub path p, and checks that the path
// and the front matter agree on thread, seq, kind and version.
func ParseFile(p string, data []byte) (Message, error) {
	l, err := ParsePath(p)
	if err != nil {
		return Message{}, err
	}
	m, err := Parse(data)
	if err != nil {
		return Message{}, fmt.Errorf("%s: %w", p, err)
	}
	if want := LocationOf(l.Year, m); want != l {
		return Message{}, fmt.Errorf("%s: the front matter says this message belongs at %s", p, want.Path())
	}
	return m, nil
}
