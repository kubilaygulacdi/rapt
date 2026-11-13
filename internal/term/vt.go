package term

import (
	"fmt"
	"io"
	"sync"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
)

// vtEmu is the Emulator backed by charmbracelet/x/vt.
type vtEmu struct {
	mu  sync.Mutex
	e   *vt.Emulator
	on  map[ansi.Mode]bool // modes the child set; x/vt keeps its own private
	err error
}

// NewVT returns an Emulator backed by charmbracelet/x/vt. Its replies to the
// child's queries go to reply.
func NewVT(cols, rows int, reply io.Writer) Emulator {
	v := &vtEmu{e: vt.NewEmulator(cols, rows), on: map[ansi.Mode]bool{}}
	v.e.SetCallbacks(vt.Callbacks{
		EnableMode:  func(m ansi.Mode) { v.on[m] = true },
		DisableMode: func(m ansi.Mode) { delete(v.on, m) },
	})
	// x/vt writes replies into a synchronous pipe: drain it, or a query
	// would block Write forever. The copy ends when Close closes the pipe.
	go func() { _, _ = io.Copy(reply, v.e) }()
	return v
}

// lock takes the mutex and reports whether the engine is still usable.
// Every caller defers unlock, which turns an engine panic into v.err.
func (v *vtEmu) lock() bool {
	v.mu.Lock()
	return v.err == nil
}

func (v *vtEmu) unlock() {
	if r := recover(); r != nil {
		v.err = fmt.Errorf("vt emulator panic: %v", r)
	}
	v.mu.Unlock()
}

func (v *vtEmu) Write(p []byte) (int, error) {
	defer v.unlock()
	if v.lock() {
		_, _ = v.e.Write(p)
	}
	return len(p), nil
}

func (v *vtEmu) Resize(cols, rows int) {
	defer v.unlock()
	if v.lock() {
		v.e.Resize(cols, rows)
	}
}

func (v *vtEmu) Size() (cols, rows int) {
	defer v.unlock()
	v.lock() // the size stays readable after a panic
	return v.e.Width(), v.e.Height()
}

func (v *vtEmu) Line(y int) []Cell {
	defer v.unlock()
	if !v.lock() {
		return nil
	}
	if y >= 0 {
		out := make([]Cell, v.e.Width())
		for x := range out {
			out[x] = cell(v.e.CellAt(x, y))
		}
		return out
	}
	sb := v.e.Scrollback()
	if sb == nil || v.e.IsAltScreen() || -y > sb.Len() {
		return nil
	}
	line := sb.Line(sb.Len() + y)
	out := make([]Cell, len(line))
	for x := range line {
		out[x] = cell(&line[x])
	}
	return out
}

func (v *vtEmu) ScrollbackLen() int {
	defer v.unlock()
	if !v.lock() {
		return 0
	}
	if sb := v.e.Scrollback(); sb != nil && !v.e.IsAltScreen() { // x/vt returns the main one
		return sb.Len()
	}
	return 0
}

func (v *vtEmu) Cursor() Cursor {
	defer v.unlock()
	if !v.lock() {
		return Cursor{}
	}
	p := v.e.CursorPosition()
	return Cursor{X: p.X, Y: p.Y, Visible: !v.e.CursorHidden()}
}

func (v *vtEmu) Modes() Modes {
	defer v.unlock()
	if !v.lock() {
		return Modes{}
	}
	m := Modes{
		AltScreen:      v.e.IsAltScreen(),
		AppCursorKeys:  v.on[ansi.ModeCursorKeys],
		BracketedPaste: v.on[ansi.ModeBracketedPaste],
		MouseSGR:       v.on[ansi.ModeMouseExtSgr],
	}
	for i, mode := range []ansi.Mode{ansi.ModeMouseX10, ansi.ModeMouseNormal, ansi.ModeMouseButtonEvent, ansi.ModeMouseAnyEvent} {
		if v.on[mode] {
			m.Mouse = Mouse(i + 1)
		}
	}
	return m
}

func (v *vtEmu) Err() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.err
}

// Close ends the reply copy by closing x/vt's reply pipe. Not e.Close: it
// sets a flag that Read, running in the copy, reads unsynchronized.
func (v *vtEmu) Close() error {
	return v.e.InputPipe().(io.Closer).Close()
}

var attrs = [...]struct {
	uv uint8
	a  Attr
}{
	{uv.AttrBold, Bold}, {uv.AttrFaint, Faint}, {uv.AttrItalic, Italic},
	{uv.AttrBlink | uv.AttrRapidBlink, Blink}, {uv.AttrReverse, Reverse},
	{uv.AttrConceal, Conceal}, {uv.AttrStrikethrough, Strike},
}

func cell(c *uv.Cell) Cell {
	if c == nil {
		return Cell{Content: " ", Width: 1}
	}
	out := Cell{Content: c.Content, Width: c.Width, Fg: c.Style.Fg, Bg: c.Style.Bg}
	for _, m := range attrs {
		if c.Style.Attrs&m.uv != 0 {
			out.Attrs |= m.a
		}
	}
	if c.Style.Underline != uv.UnderlineNone {
		out.Attrs |= Underline
	}
	return out
}
