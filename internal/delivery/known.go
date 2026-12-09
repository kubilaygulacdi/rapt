package delivery

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// Learned is an answer delivered to me, as rapt_known and 'rapt known'
// show what my side learned from a project: the delivery, the answer's
// checked ids, and text copied from the thread's valid messages.
type Learned struct {
	Record
	From   string // who answered
	Commit string // the commit it was answered at
	Title  string // the request's title
	Items  []flow.Item
}

// Known returns what was delivered to me, recorded in dir, from my threads
// to project: each answer still a valid answer to my request on the hub,
// byte for byte as delivered, newest delivery first: my record's time, not
// the time the answer claims; an item a corrected answer delivered later
// replaced (flow.Replaced) is left out. With topic, one plain word, only the items
// whose thread title, question or answer holds it, case aside, and no
// answer with none. hidden counts the deliveries in my threads to project
// that are not shown: no longer valid on the hub as delivered, or with no
// **A<n>.** line. A thread whose request is no longer a valid one of mine
// can't be told to be project's, and is left out; a read that fails fails.
func Known(f *flow.Flow, dir, project, topic string) (out []Learned, hidden int, err error) {
	if !ValidTopic(topic) {
		return nil, 0, fmt.Errorf("topic %.50q is not one plain word", topic)
	}
	threads, err := delivered(dir)
	for _, thread := range threads {
		if err != nil {
			break
		}
		var recs []Record
		if recs, err = Of(dir, thread); err != nil {
			break
		}
		req, valid, merr := mine(f, thread)
		if errors.Is(merr, errNotMine) || merr == nil && req.To.Project != project {
			continue
		} else if err = merr; err != nil {
			break
		}
		var asked, given []message.Message // given: the answers delivered as they are on the hub
		for _, m := range valid {
			asked = append(asked, m.Msg)
			if slices.ContainsFunc(recs, func(r Record) bool { return m.Msg.Kind == message.KindAnswer && m.Path == r.Path && m.Sum == r.SHA256 }) {
				given = append(given, m.Msg)
			}
		}
		for _, r := range recs {
			i := slices.IndexFunc(valid, func(m flow.Msg) bool {
				return m.Msg.Kind == message.KindAnswer && m.Path == r.Path && m.Sum == r.SHA256
			})
			var l Learned
			if i >= 0 {
				a := valid[i].Msg
				l = Learned{Record: r, From: a.From, Commit: a.Ref.Commit, Title: flow.Title(req), Items: flow.Items(a, asked)}
			}
			if len(l.Items) == 0 {
				hidden++
				continue
			}
			if l.Items = slices.DeleteFunc(l.Items, func(it flow.Item) bool { return flow.Replaced(valid[i].Msg, it.Q, given) }); len(l.Items) == 0 {
				continue // all of it said again, in a corrected answer
			}
			if topic != "" && !strings.Contains(strings.ToLower(l.Title), strings.ToLower(topic)) {
				l.Items = slices.DeleteFunc(l.Items, func(it flow.Item) bool { return !it.Has(topic) })
			}
			if len(l.Items) > 0 {
				out = append(out, l)
			}
		}
	}
	if err != nil {
		return nil, 0, fmt.Errorf("read what was delivered to you: %w", err)
	}
	slices.SortFunc(out, func(x, y Learned) int {
		return cmp.Or(y.Delivered.Compare(x.Delivered), strings.Compare(y.Thread, x.Thread), y.Seq-x.Seq)
	})
	return out, hidden, nil
}

// ValidTopic reports whether topic is one plain word, or "" for none.
func ValidTopic(topic string) bool {
	return !strings.ContainsAny(topic, " \t\n") && flow.Printable(topic) == topic
}

// Age is how long ago l was delivered, short, as of now.
func (l Learned) Age(now time.Time) string { return flow.Age(now.Sub(l.Delivered)) }

// delivered is the threads with a record in dir, none if dir is missing.
func delivered(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []string
	for _, e := range entries {
		n, ok := strings.CutSuffix(e.Name(), ".json")
		if i := strings.LastIndex(n, "-"); ok && i > 0 && message.ValidThreadID(n[:i]) && !slices.Contains(out, n[:i]) {
			out = append(out, n[:i])
		}
	}
	return out, err
}
