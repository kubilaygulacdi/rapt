package flow

import (
	"fmt"
	"slices"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// maxEarlier and maxEarlierBytes bound what Earlier lists.
const maxEarlier, maxEarlierBytes = 8, 6 << 10

// Earlier is what the project thread asks already answered the same asker,
// so its answering agent stays consistent (docs/design.md §5): each valid
// answer on the hub in a thread to that project asked from the same
// project by one of its owners, when the asker owns the project the
// request names (ref.project), else asked by the same person; this
// thread's earlier answers too. Newest first, each as its thread's title,
// thread, date and commit, then one line per question: the question in
// short and the answer's first sentence (Item.Short), but one a corrected
// answer replaced (Replaced). At most maxEarlier
// answers and about maxEarlierBytes, "…" ending a cut answer; "" if there
// is none.
func (f *Flow) Earlier(thread string) (string, error) {
	ts, _, err := f.Status("")
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(ts, func(t message.Thread) bool { return t.ID == thread })
	if i < 0 {
		return "", fmt.Errorf("no valid thread %s on the hub", thread)
	}
	req := ts[i].Messages[0]
	// ref.project is the asker's claim, checked by no one: it stands for
	// the asker only when an owner of that project's current card wrote it.
	var owners []string
	if req.Ref.Project != "" {
		owners, _ = f.owners(req.Ref.Project)
	}
	byProject := slices.Contains(owners, req.From)
	var all []earlier
	for _, t := range ts {
		r := t.Messages[0]
		same := r.From == req.From
		if byProject {
			same = r.Ref.Project == req.Ref.Project && slices.Contains(owners, r.From)
		}
		if r.To.Project != req.To.Project || !same {
			continue
		}
		for _, m := range t.Messages {
			if m.Kind == message.KindAnswer {
				all = append(all, earlier{title(r), m, t.Messages})
			}
		}
	}
	return list(all), nil
}

// earlier is an answer, its thread's title and the thread's valid messages.
type earlier struct {
	title string
	m     message.Message
	asked []message.Message
}

// list is Earlier's text of all.
func list(all []earlier) string {
	slices.SortFunc(all, func(x, y earlier) int { return y.m.Created.Compare(x.m.Created) })
	var b strings.Builder
	for n, e := range all {
		if n == maxEarlier || b.Len() > maxEarlierBytes {
			fmt.Fprintf(&b, "And %s, not listed.\n", count(len(all)-n, "older answer"))
			break
		}
		fmt.Fprintf(&b, "%q in %s, answered %s at %.7s by %s:\n", short(e.title, shortT), e.m.Thread, e.m.Created.Format("2006-01-02"), e.m.Ref.Commit, e.m.From)
		for _, it := range Items(e.m, e.asked) {
			if Replaced(e.m, it.Q, e.asked) {
				continue // a corrected answer of the thread says it now
			}
			if b.Len() > maxEarlierBytes {
				b.WriteString("  …\n")
				break
			}
			fmt.Fprintf(&b, "  %s\n", it.Short(e.m.From))
		}
	}
	return b.String()
}
