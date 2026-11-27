package term

import (
	"bytes"
	"io"
	"testing"
)

// TestControlStringText: non-ASCII text inside an OSC, DCS, APC, PM or SOS
// never ends the string early, so none of it reaches the screen, whether
// the stream arrives in one write or is split between two at any byte.
func TestControlStringText(t *testing.T) {
	const frame = "\x1b[Hok ✻ done"
	tests := []struct {
		name, in, want string
	}{
		{"OSC title with 0x9C, BEL", "\x1b]0;✳ Claude Code\x07", ""},
		{"OSC title without 0x9C, BEL", "\x1b]0;◐ Claude Code\x07", ""},
		{"OSC title, ESC backslash", "\x1b]0;✳ Claude Code\x1b\\", ""},
		{"OSC 2 with 4-byte rune", "\x1b]2;🜂 a\u009c\x07", ""},
		{"DCS", "\x1bPq✳ data\x1b\\", ""},
		{"APC", "\x1b_✳ data\x1b\\", ""},
		{"PM", "\x1b^é data\x1b\\", ""},
		{"SOS", "\x1bXé data\x1b\\", ""},
		{"8-bit OSC introducer", "\x9d0;✳ title\x07", ""},
		{"CAN aborts the string", "\x1b]0;✳ x\x18after", "after"},
		{"lone 8-bit ST ends the string", "\x1b]0;title\x9cafter", "after"},
		{"stray bytes in a string", "\x1b]0;\x80\xbf\xff\x9c", ""},
		{"OSC 8 link keeps its text", "\x1b]8;;https://example.com/\x07link\x1b]8;;\x07", "link"},
		{"title then a frame", "\x1b]0;✳ Claude Code\x07" + frame, "ok ✻ done"},
		{"title between words", "a\x1b]0;✳ Claude Code\x07b", "ab"},
		{"plain UTF-8 text", "✳ Claude ✻ é 🜂", "✳ Claude ✻ é 🜂"},
		{"ESC inside a rune outside a string", "\xe2\x1b]x", "�x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for cut := 0; cut <= len(tt.in); cut++ {
				e := NewVT(30, 2, io.Discard)
				_, _ = e.Write([]byte(tt.in[:cut]))
				_, _ = e.Write([]byte(tt.in[cut:]))
				got := screen(e)
				_ = e.Close()
				if want := tt.want + "\n"; got != want {
					t.Fatalf("split at %d: screen %q, want %q", cut, got, want)
				}
			}
		})
	}
}

func TestStrFilterBytes(t *testing.T) {
	tests := []struct{ in, want string }{
		{"\x1b]0;✳ Claude Code\x07", "\x1b]0;? Claude Code\x07"},
		{"\x1b]0;\xe2\x9c\xb3\x9c", "\x1b]0;?\x9c"},
		{"\x1b]0;\xe2x\x07", "\x1b]0;?x\x07"},
		{"\x1b]52;c;aGVsbG8=\x07", "\x1b]52;c;aGVsbG8=\x07"},
		{"\x1b]0;a\x1b]0;é\x07é", "\x1b]0;a\x1b]0;?\x07é"},
		{"\x1bPq\x07é\x1b\\", "\x1bPq\x07?\x1b\\"},
		{"✳ text", "✳ text"},
	}
	for _, tt := range tests {
		var f strFilter
		if got := f.filter([]byte(tt.in)); string(got) != tt.want {
			t.Errorf("filter(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestStrFilterNoCopy(t *testing.T) {
	var f strFilter
	p := []byte("✳ text \x1b]0;ascii\x07")
	if got := f.filter(p); &got[0] != &p[0] || !bytes.Equal(got, p) {
		t.Error("filter copied a write it did not change")
	}
}
