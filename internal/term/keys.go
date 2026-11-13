package term

import (
	"fmt"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// csiKeys are the keys xterm sends as CSI (or SS3) sequences: CSI n ~ for
// the tilde keys, CSI final (SS3 final in application mode) for the others.
var csiKeys = map[rune]struct {
	n     int
	final byte
}{
	tea.KeyUp: {1, 'A'}, tea.KeyDown: {1, 'B'}, tea.KeyRight: {1, 'C'}, tea.KeyLeft: {1, 'D'},
	tea.KeyHome: {1, 'H'}, tea.KeyEnd: {1, 'F'},
	tea.KeyF1: {1, 'P'}, tea.KeyF2: {1, 'Q'}, tea.KeyF3: {1, 'R'}, tea.KeyF4: {1, 'S'},
	tea.KeyInsert: {2, '~'}, tea.KeyDelete: {3, '~'}, tea.KeyPgUp: {5, '~'}, tea.KeyPgDown: {6, '~'},
	tea.KeyF5: {15, '~'}, tea.KeyF6: {17, '~'}, tea.KeyF7: {18, '~'}, tea.KeyF8: {19, '~'},
	tea.KeyF9: {20, '~'}, tea.KeyF10: {21, '~'}, tea.KeyF11: {23, '~'}, tea.KeyF12: {24, '~'},
}

// EncodeKey returns the bytes xterm sends for k under the child's modes, or
// nil for a key it has no encoding for. Alt prefixes ESC. Shift+Enter sends
// ESC CR like Alt+Enter: a newline without submit in line editors such as
// Claude Code's.
func EncodeKey(k tea.Key, m Modes) []byte {
	mod := k.Mod & (tea.ModShift | tea.ModAlt | tea.ModCtrl | tea.ModMeta)
	shift, ctrl := mod.Contains(tea.ModShift), mod.Contains(tea.ModCtrl)
	alt := mod.Contains(tea.ModAlt) || mod.Contains(tea.ModMeta)
	if ck, ok := csiKeys[k.Code]; ok {
		p := xtermMod(mod)
		switch {
		case ck.final == '~' && p > 1:
			return fmt.Appendf(nil, "\x1b[%d;%d~", ck.n, p)
		case ck.final == '~':
			return fmt.Appendf(nil, "\x1b[%d~", ck.n)
		case p > 1:
			return fmt.Appendf(nil, "\x1b[1;%d%c", p, ck.final)
		case ck.final >= 'P' || m.AppCursorKeys: // F1–F4 always use SS3
			return []byte{0x1b, 'O', ck.final}
		}
		return []byte{0x1b, '[', ck.final}
	}
	var s string
	switch c := k.Code; {
	case c == tea.KeyEnter:
		s, alt = "\r", alt || shift
	case c == tea.KeyTab && shift:
		return []byte("\x1b[Z")
	case c == tea.KeyTab:
		s = "\t"
	case c == tea.KeyBackspace && ctrl:
		s = "\x08"
	case c == tea.KeyBackspace:
		s = "\x7f"
	case c == tea.KeyEscape:
		s = "\x1b"
	case ctrl:
		b, ok := ctrlByte(c)
		if !ok {
			return nil
		}
		s = string(rune(b))
	case k.Text != "":
		s = k.Text
	case c <= unicode.MaxRune && unicode.IsPrint(c):
		if shift {
			c = unicode.ToUpper(c)
		}
		s = string(c)
	default:
		return nil
	}
	if alt {
		s = "\x1b" + s
	}
	return []byte(s)
}

// xtermMod is xterm's modifier parameter: 1 plus the modifier bits.
func xtermMod(m tea.KeyMod) int {
	p := 1
	for i, bit := range []tea.KeyMod{tea.ModShift, tea.ModAlt, tea.ModCtrl, tea.ModMeta} {
		if m.Contains(bit) {
			p += 1 << i
		}
	}
	return p
}

// ctrlByte is the C0 byte for ctrl+c.
func ctrlByte(c rune) (byte, bool) {
	switch {
	case c >= 'a' && c <= 'z':
		return byte(c - 'a' + 1), true
	case c >= '@' && c <= '_': // @, A–Z, [ \ ] ^ _
		return byte(c - '@'), true
	case c == ' ' || c == '2':
		return 0, true
	case c == '/':
		return 0x1f, true
	case c == '?':
		return 0x7f, true
	}
	return 0, false
}

// EncodeMouse returns the report for a mouse event at pane-relative cells,
// or nil when the child's mouse mode does not ask for it.
func EncodeMouse(ev tea.MouseMsg, m Modes) []byte {
	mo := ev.Mouse()
	_, motion := ev.(tea.MouseMotionMsg)
	_, release := ev.(tea.MouseReleaseMsg)
	switch {
	case m.Mouse == MouseOff || mo.X < 0 || mo.Y < 0,
		motion && (m.Mouse < MouseButton || m.Mouse == MouseButton && mo.Button == tea.MouseNone),
		release && m.Mouse == MouseX10:
		return nil
	}
	if m.Mouse == MouseX10 {
		mo.Mod = 0
	}
	if release && !m.MouseSGR {
		mo.Button = tea.MouseNone // X10 bytes report any release as button 3
	}
	b := ansi.EncodeMouseButton(mo.Button, motion,
		mo.Mod.Contains(tea.ModShift), mo.Mod.Contains(tea.ModAlt), mo.Mod.Contains(tea.ModCtrl))
	if m.MouseSGR {
		return []byte(ansi.MouseSgr(b, mo.X, mo.Y, release))
	}
	if mo.X > 222 || mo.Y > 222 { // past what one X10 byte can carry
		return nil
	}
	return []byte(ansi.MouseX10(b, mo.X, mo.Y))
}

// EncodePaste returns pasted text as the child expects it: line ends as CR,
// as a terminal sends them, and wrapped in bracketed-paste markers if the
// child asked for those. An end marker inside the text is dropped, so a
// paste cannot end itself early and type the rest as keys.
func EncodePaste(text string, m Modes) []byte {
	text = strings.NewReplacer("\r\n", "\r", "\n", "\r").Replace(text)
	if !m.BracketedPaste {
		return []byte(text)
	}
	return []byte(ansi.BracketedPasteStart + strings.ReplaceAll(text, ansi.BracketedPasteEnd, "") + ansi.BracketedPasteEnd)
}
