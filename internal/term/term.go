// Package term is rapt's pane engine: a child process on a PTY whose output
// feeds a VT emulator, and the encoding of keys, mouse and paste into the
// bytes the child expects.
//
// Everything engine-specific sits behind Emulator, so the x/vt backend can be
// swapped (e.g. for go-libghostty) without touching Session or the UI.
package term

import (
	"image/color"
	"io"
)

// Emulator is a virtual terminal: it parses what a child writes and keeps the
// screen, the scrollback, the cursor and the modes. Implementations are safe
// for concurrent use. A panic inside the engine is recovered: Err reports it,
// and from then on the emulator ignores writes and reads as blank.
//
// An emulator answers the child's queries (device attributes, cursor
// position) by writing to the reply writer it was made with.
type Emulator interface {
	io.Writer // the child's output
	Resize(cols, rows int)
	Size() (cols, rows int)
	// Line returns a copy of screen row y, 0 at the top. A negative y reads
	// the scrollback: -1 is the line that scrolled off last. Scrollback
	// lines keep the width they had, so they may be shorter or longer.
	Line(y int) []Cell
	ScrollbackLen() int
	Cursor() Cursor
	Modes() Modes
	Err() error
	Close() error
}

// Cell is one screen cell.
type Cell struct {
	Content string // one grapheme cluster; "" in the cell after a wide one
	Width   int    // 1 or 2; 0 in the cell after a wide one
	Fg, Bg  color.Color
	Attrs   Attr
}

// Attr is a set of text attributes.
type Attr uint8

// Text attributes.
const (
	Bold Attr = 1 << iota
	Faint
	Italic
	Underline
	Blink
	Reverse
	Conceal
	Strike
)

// Cursor is the cursor position, 0-based, and whether the child shows it.
type Cursor struct {
	X, Y    int
	Visible bool
}

// Mouse is the mouse reporting a child asked for, from least to most.
type Mouse uint8

// Mouse reporting modes (DEC private modes 9, 1000, 1002, 1003).
const (
	MouseOff    Mouse = iota
	MouseX10          // presses only
	MouseNormal       // presses and releases
	MouseButton       // plus motion while a button is down
	MouseAny          // plus all motion
)

// Modes are the terminal modes that change what input the child expects.
type Modes struct {
	AltScreen      bool
	AppCursorKeys  bool // DECCKM: arrows send ESC O x
	BracketedPaste bool
	Mouse          Mouse
	MouseSGR       bool // mode 1006: SGR coordinates instead of X10 bytes
}
