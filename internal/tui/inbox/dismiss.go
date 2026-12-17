package inbox

import (
	"slices"

	tea "charm.land/bubbletea/v2"
)

// Keep the checked history and news for routing future replies. A new draft
// always shows, even if its underlying conversation was removed here.
func (s *snapshot) filterDismissed() {
	for i := range s.secs[:2] {
		s.secs[i] = slices.DeleteFunc(s.secs[i], func(r row) bool {
			return r.kind != 'D' && s.dismissals.Dismissed(s.states[r.thread])
		})
	}
}

// A handoff in progress still needs its row, including the retry spinner.
func (m *Model) canDismiss(r row) bool {
	return (r.kind == 't' || r.kind == 'R' || r.kind == 'A') &&
		m.giving[r.thread] == nil && m.replying[r.thread] == 0 &&
		(r.kind != 'A' || m.handing[r.thread] != r.seq)
}

// Bind both the menu and its confirmation to the thread the person saw.
// A document row's seq stays zero even when a new reply arrives.
func (m *Model) confirmDismiss(mn *menu) {
	store := m.snap.dismissals
	unchanged := func() bool {
		r := m.selected()
		return r.thread == mn.thread && m.canDismiss(r) && len(mn.messages) > 0 &&
			store == m.snap.dismissals && slices.EqualFunc(mn.messages, m.snap.states[r.thread].Messages, same)
	}
	const changed = "That thread changed. Open its menu again."
	if !unchanged() {
		m.note, m.bad = changed, true
		return
	}
	m.question = &question{"Delete for me?", func() tea.Cmd {
		if !unchanged() {
			m.note, m.bad = changed, true
			return nil
		}
		if err := store.Dismiss(m.snap.states[mn.thread]); err != nil {
			m.note, m.bad = "Could not delete locally: "+err.Error(), true
			return nil
		}
		m.recheckDismissals = m.syncing
		for i := range m.snap.secs[:2] {
			m.snap.secs[i] = slices.DeleteFunc(m.snap.secs[i], func(r row) bool { return r.thread == mn.thread })
		}
		m.thread, m.scroll, m.full = false, 0, ""
		if !m.selected().pick() {
			m.move(1)
			if !m.selected().pick() {
				m.move(-1)
			}
			if !m.selected().pick() {
				m.cur = 0 // no rows left: do not anchor the next sync to TEAM
			}
		}
		m.note, m.bad, m.notice = "", false, "Deleted here."
		return nil
	}}
}
