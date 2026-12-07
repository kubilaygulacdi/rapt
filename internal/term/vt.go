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
	str strFilter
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
		_, _ = v.e.Write(v.str.filter(p))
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

// strFilter keeps non-ASCII text inside a control string (OSC, DCS, SOS, PM,
// APC) away from x/ansi's parser, which reads a UTF-8 byte there as a C1
// control: the 0x9C in "✳" (E2 9C B3) ends an OSC as ST, and any lead byte
// ends an SOS, PM or APC, so the rest of a window title lands on the screen.
// Each UTF-8 sequence inside a string becomes one '?', any other byte from
// 0x80 up becomes '?' too, except a lone 0x9C, which stays the 8-bit ST that
// ends the string. rapt reads nothing out of these strings. Text outside them
// passes untouched. The state carries over between writes, since a sequence
// can be split between two reads from the PTY.
type strFilter struct {
	state uint8 // fGround, fEsc, fOSC or fStr
	n     int   // continuation bytes still to come of the current rune
}

const (
	fGround uint8 = iota // outside a string
	fEsc                 // right after ESC
	fOSC                 // in an OSC, which BEL also ends
	fStr                 // in a DCS, SOS, PM or APC
)

// filter returns p with the bytes inside control strings made safe. It
// returns p itself when nothing changes.
func (f *strFilter) filter(p []byte) []byte {
	var out []byte // nil until a byte changes
	for i, b := range p {
		c, keep := f.step(b)
		if out == nil && (!keep || c != b) {
			out = append(make([]byte, 0, len(p)), p[:i]...)
		}
		if out != nil && keep {
			out = append(out, c)
		}
	}
	if out == nil {
		return p
	}
	return out
}

// step advances the state by b, mirroring x/ansi's parser, and returns the
// byte to pass on in its place, if any.
func (f *strFilter) step(b byte) (byte, bool) {
	switch f.state {
	case fOSC, fStr:
		if f.n > 0 && b >= 0x80 && b <= 0xBF {
			f.n-- // the rest of a rune already passed on as '?'
			return 0, false
		}
		f.n = 0
		switch {
		case b == 0x1B:
			f.state = fEsc
		case b == 0x18 || b == 0x1A || b == 0x9C || (b == 0x07 && f.state == fOSC):
			f.state = fGround // CAN or SUB abort; ST and BEL in an OSC end
		case b >= 0x80:
			f.n = utf8Tail(b)
			return '?', true
		}
		return b, true
	case fEsc:
		switch b {
		case ']':
			f.state = fOSC
			return b, true
		case 'P', 'X', '^', '_':
			f.state = fStr
			return b, true
		}
		f.state = fGround
	}
	// Outside a string the parser takes a UTF-8 lead and then as many bytes
	// as the rune needs, whatever they are.
	if f.n > 0 {
		f.n--
		return b, true
	}
	switch {
	case b == 0x1B:
		f.state = fEsc
	case b == 0x9D:
		f.state = fOSC
	case b == 0x90 || b == 0x98 || b == 0x9E || b == 0x9F:
		f.state = fStr
	default:
		f.n = utf8Tail(b)
	}
	return b, true
}

// utf8Tail is how many continuation bytes follow the UTF-8 lead byte b, as
// x/ansi's parser counts them: 0 for a byte that leads no rune.
func utf8Tail(b byte) int {
	switch {
	case b >= 0xC2 && b <= 0xDF:
		return 1
	case b >= 0xE0 && b <= 0xEF:
		return 2
	case b >= 0xF0 && b <= 0xF4:
		return 3
	}
	return 0
}
