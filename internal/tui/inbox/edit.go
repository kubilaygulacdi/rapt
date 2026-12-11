package inbox

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

// Editing a draft, the menu's Edit: its text, the markdown below rapt's
// front matter (the title line, the context, each **Q<n>.** question or
// **A<n>.** [status] answer), goes to a file in rapt's data directory
// (0600, never the system's temp directory), which my editor
// (Deps.Editor) opens: in a new pane of the workspace (EditRun), or alone
// ('rapt inbox --tui') on the whole terminal. When it exits, rapt reads
// the file back and makes it the draft as 'rapt approve --edit' does
// (flow.Edit: the questions or answers are read again from it, the size
// checked, the change audited); text it can't read keeps the earlier
// draft, and says why. The file is removed then. The thread's approve
// lock is held meanwhile, so nothing sends the draft while it changes;
// what is sent is still only what I then approve.

// editing is a draft open in my editor: its thread and seq, the flow it
// was read with, the draft as it was, the file and the approve lock.
type editing struct {
	thread string
	seq    int
	title  string
	f      *flow.Flow
	dr     message.Message
	file   string
	unlock func()
	start  time.Time // when my editor started
}

// quickEditor is how soon an editor that returns with nothing changed
// returned at once, as an editor does that hands the file to a window of
// its own already open (notepad on Windows 11): it never waited for me.
const quickEditor = 2 * time.Second

// staleEdit is how old a file of an edit left behind is before an edit
// that starts removes it: one whose editor returned at once and saved it
// later.
const staleEdit = 24 * time.Hour

// done releases what e holds: the lock and the file.
func (e *editing) done() {
	e.unlock()
	os.Remove(e.file)
}

// EditRun asks the workspace to run my editor on a draft's file in a new
// pane beside the others (app.Runner): Run is its command, Done what its
// exit reports back to the inbox. 'rapt inbox --tui' runs it on the
// terminal instead.
type EditRun struct {
	argv []string
	dir  string
	name string
	e    *editing
}

func (r EditRun) Run() (argv []string, dir, name string) { return r.argv, r.dir, r.name }
func (r EditRun) Done(err error) tea.Msg                 { return edited{r.e, err} }

type (
	// editReady is the draft's file written and my editor's command, or
	// why not.
	editReady struct {
		e    *editing
		argv []string
		err  error
	}
	// edited is my editor's exit on e, and how it exited.
	edited struct {
		e   *editing
		err error
	}
	// editSaved is what came of the edit.
	editSaved struct {
		note string
		err  error
	}
)

// startEdit opens my draft at seq in thread in my editor: off the UI
// goroutine it takes the approve lock, reads the draft and writes its
// text to the file.
func (m *Model) startEdit(thread string, seq int, title string) tea.Cmd {
	switch {
	case m.editing != nil:
		m.note, m.bad = "Finish the edit open in your editor first: save and quit it.", true
		return nil
	case m.deps.Editor == nil:
		m.note, m.bad = "No editor here: run rapt approve --edit "+thread+" in a terminal.", true
		return nil
	}
	m.note, m.bad = "opening your editor…", false
	delete(m.reads, thread) // what I read may change
	ctx, d := m.ctx, m.deps
	return func() tea.Msg {
		f, err := d.Open(ctx)
		if err != nil {
			return editReady{err: err}
		}
		unlock, err := f.Lock(thread)
		if err != nil {
			return editReady{err: err}
		}
		sweepEdits(f.Data, time.Now())
		e := &editing{thread: thread, seq: seq, title: title, f: f, unlock: unlock}
		var argv []string
		if e.dr, err = f.DraftAt(thread, seq); err == nil {
			e.file, err = editFile(f.Data, thread, e.dr.Body)
		}
		if err == nil {
			argv, err = d.Editor(e.file)
		}
		if err != nil {
			e.done()
			return editReady{err: err}
		}
		return editReady{e: e, argv: argv}
	}
}

// same reports whether a and b are the same draft, byte for byte.
func same(a, b message.Message) bool {
	x, err := message.Render(a)
	y, err2 := message.Render(b)
	return err == nil && err2 == nil && bytes.Equal(x, y)
}

// sweepEdits removes the files of edits left behind in dir, those over
// staleEdit old: rapt's own names only, regular files only.
func sweepEdits(dir string, now time.Time) {
	old, _ := filepath.Glob(filepath.Join(dir, ".edit-*.md"))
	for _, p := range old {
		if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() && now.Sub(st.ModTime()) > staleEdit {
			os.Remove(p)
		}
	}
}

// editFile writes body to a new file, 0600, in dir, and returns its path.
func editFile(dir, thread, body string) (string, error) {
	tmp, err := os.CreateTemp(dir, ".edit-"+thread+"-*.md")
	if err != nil {
		return "", fmt.Errorf("write the draft for your editor: %w", err)
	}
	_, err = tmp.WriteString(body)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", fmt.Errorf("write the draft for your editor: %w", err)
	}
	return tmp.Name(), nil
}

// editMsg handles the edit's messages.
func (m *Model) editMsg(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case editReady:
		if msg.err != nil {
			m.note, m.bad = msg.err.Error(), true
			return nil
		}
		msg.e.start = m.now()
		m.editing, m.thread = msg.e, false
		m.note, m.bad = "Editing "+msg.e.title+" in your editor: save and quit it to keep your changes.", false
		run := EditRun{argv: msg.argv, dir: msg.e.f.Data, name: "edit " + msg.e.thread, e: msg.e}
		return func() tea.Msg { return run }
	case edited:
		if msg.e != m.editing {
			return nil
		}
		e, err, took := msg.e, msg.err, m.now().Sub(msg.e.start)
		return func() tea.Msg {
			note, serr := saveEdit(e, err, took)
			return editSaved{note, serr}
		}
	case editSaved:
		m.editing = nil
		m.note, m.bad = msg.note, msg.err != nil
		if msg.err != nil {
			m.note = msg.err.Error()
		}
		return m.sync()
	case deleted:
		m.note, m.bad = msg.note, msg.err != nil
		if msg.err != nil {
			m.note = msg.err.Error()
		}
		return m.sync()
	}
	return nil
}

// saveEdit makes e's file, as my editor left it, the draft, unless the
// editor failed, nothing changed, the draft changed meanwhile, or rapt
// can't read the text; then it releases the lock and removes the file.
// took is how long the editor ran: one that returned at once with nothing
// changed never waited for me, and the note says how to set one that does.
func saveEdit(e *editing, run error, took time.Duration) (note string, err error) {
	defer e.done()
	if run != nil {
		return "", fmt.Errorf("your editor stopped with an error (%v): the draft is as it was", run)
	}
	b, err := os.ReadFile(e.file)
	if err != nil {
		return "", fmt.Errorf("read your edit: %w; the draft is as it was", err)
	}
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")) // as a Windows editor may save it
	if string(b) == e.dr.Body && took < quickEditor {
		return "", errors.New("Your editor returned at once; nothing was changed. Set EDITOR to an editor that waits (for example code --wait).")
	} else if string(b) == e.dr.Body {
		return "No change: the draft is as it was.", nil
	}
	was, err := message.Render(e.dr)
	if err != nil {
		return "", err
	}
	if now, err := e.f.DraftAt(e.thread, e.seq); err != nil {
		return "", fmt.Errorf("your edit was not saved: %w", err)
	} else if !same(now, e.dr) {
		return "", errors.New("your edit was not saved: the draft changed while you edited it")
	}
	dr, err := e.f.Edit(e.dr, append(was[:len(was)-len(e.dr.Body):len(was)-len(e.dr.Body)], b...))
	if err != nil {
		return "", fmt.Errorf("your edit was not saved, the draft is as it was: %w", err)
	}
	note = fmt.Sprintf("Saved your edit of %s.", e.title)
	if out, err := message.Render(dr); err == nil {
		if n := len(scan.Scan(string(out))); n > 0 {
			note += fmt.Sprintf(" The scanner flags %d %s: you check each before it is sent.", n, map[bool]string{true: "line", false: "lines"}[n == 1])
		}
	}
	if left, todo := flow.Left(dr); dr.Kind == message.KindAnswer && (len(left) > 0 || todo) {
		_, full := unfinished(dr)
		note += " Still to do: " + full + "."
	}
	return note, nil
}

// deleted is what came of deleting a draft.
type deleted struct {
	note string
	err  error
}

// deleteDraft deletes seen, my draft as I saw it, after y on its confirm
// line: with the thread's approve lock, so nothing sends it meanwhile,
// through the drafts store, which audits it, and only if it is still the
// draft at its seq, byte for byte: a draft that changed since (a new
// version, an agent's edit) stays, and the note says so. Nothing is sent.
func (m *Model) deleteDraft(seen message.Message) tea.Cmd {
	ctx, d := m.ctx, m.deps
	thread, seq := seen.Thread, seen.Seq
	return func() tea.Msg {
		f, err := d.Open(ctx)
		if err != nil {
			return deleted{err: err}
		}
		unlock, err := f.Lock(thread)
		if err != nil {
			return deleted{err: err}
		}
		defer unlock()
		dr, err := f.DraftAt(thread, seq)
		if err == nil && !same(dr, seen) {
			err = errors.New("Nothing was deleted: the draft changed since you saw it. Open it again.")
		}
		if err == nil {
			err = f.Drafts.Delete(dr.Thread, dr.Seq, dr.Version)
		}
		return deleted{note: fmt.Sprintf("Deleted your draft at seq %d of %s; nothing was sent.", seq, thread), err: err}
	}
}
