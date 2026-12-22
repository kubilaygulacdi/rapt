package inbox

import (
	"time"

	"github.com/kubilaygulacdi/rapt/internal/flow"
)

// Waiting is a row of the inbox that needs me, as rapt_setup tells my
// agent of it: the thread, the project it asks (mine in the Inbox),
// whether it is in the Outbox (my threads), and what to do, in full, in
// rapt's own words. It holds nothing another person wrote: no title, no
// name, so it can go to an agent unframed.
type Waiting struct {
	Thread, Project, What string
	Ref                   string // its latest document's number, "emma 7"; "" for my draft, or none
	Outbox                bool
}

// NeedsMe is what needs me in rapt now, as a sync of the inbox lists it,
// Outbox then Inbox. It does not know of this machine's agents at work
// or the sessions rapt ui handed a thread to.
func NeedsMe(f *flow.Flow, now time.Time) ([]Waiting, error) {
	s := read(f, now)
	if s.err != nil {
		return nil, s.err
	}
	var w []Waiting
	for i, sec := range s.secs[:2] {
		for _, r := range sec {
			if r = s.holding(r, s.held[r.thread]); r.item() && r.glyph == needs {
				ref := ""
				if x, ok := number(r); ok {
					ref = s.numbers.Ref(x)
				}
				w = append(w, Waiting{Ref: ref, Thread: r.thread, Project: r.project, What: r.full, Outbox: i == 0})
			}
		}
	}
	return w, nil
}
