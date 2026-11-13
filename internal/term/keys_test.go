package term

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestEncodeKey(t *testing.T) {
	app := Modes{AppCursorKeys: true}
	tests := []struct {
		name  string
		key   tea.Key
		modes Modes
		want  string
	}{
		{"text", tea.Key{Code: 'a', Text: "a"}, Modes{}, "a"},
		{"shift text", tea.Key{Code: 'a', Mod: tea.ModShift, Text: "A"}, Modes{}, "A"},
		{"unicode text", tea.Key{Code: '漢', Text: "漢"}, Modes{}, "漢"},
		{"ctrl+a", tea.Key{Code: 'a', Mod: tea.ModCtrl}, Modes{}, "\x01"},
		{"ctrl+c", tea.Key{Code: 'c', Mod: tea.ModCtrl}, Modes{}, "\x03"},
		{"ctrl+shift+c", tea.Key{Code: 'c', Mod: tea.ModCtrl | tea.ModShift}, Modes{}, "\x03"},
		{"ctrl+[", tea.Key{Code: '[', Mod: tea.ModCtrl}, Modes{}, "\x1b"},
		{"ctrl+]", tea.Key{Code: ']', Mod: tea.ModCtrl}, Modes{}, "\x1d"},
		{"ctrl+/", tea.Key{Code: '/', Mod: tea.ModCtrl}, Modes{}, "\x1f"},
		{"ctrl+@", tea.Key{Code: '@', Mod: tea.ModCtrl}, Modes{}, "\x00"},
		{"ctrl+space", tea.Key{Code: tea.KeySpace, Mod: tea.ModCtrl}, Modes{}, "\x00"},
		{"alt+a", tea.Key{Code: 'a', Mod: tea.ModAlt}, Modes{}, "\x1ba"},
		{"alt+a with text", tea.Key{Code: 'a', Mod: tea.ModAlt, Text: "a"}, Modes{}, "\x1ba"},
		{"alt+shift+a", tea.Key{Code: 'a', Mod: tea.ModAlt | tea.ModShift}, Modes{}, "\x1bA"},
		{"ctrl+alt+a", tea.Key{Code: 'a', Mod: tea.ModCtrl | tea.ModAlt}, Modes{}, "\x1b\x01"},
		{"space", tea.Key{Code: tea.KeySpace, Text: " "}, Modes{}, " "},
		{"enter", tea.Key{Code: tea.KeyEnter}, Modes{}, "\r"},
		{"shift+enter", tea.Key{Code: tea.KeyEnter, Mod: tea.ModShift}, Modes{}, "\x1b\r"},
		{"alt+enter", tea.Key{Code: tea.KeyEnter, Mod: tea.ModAlt}, Modes{}, "\x1b\r"},
		{"ctrl+enter", tea.Key{Code: tea.KeyEnter, Mod: tea.ModCtrl}, Modes{}, "\r"},
		{"esc", tea.Key{Code: tea.KeyEscape}, Modes{}, "\x1b"},
		{"alt+esc", tea.Key{Code: tea.KeyEscape, Mod: tea.ModAlt}, Modes{}, "\x1b\x1b"},
		{"tab", tea.Key{Code: tea.KeyTab}, Modes{}, "\t"},
		{"shift+tab", tea.Key{Code: tea.KeyTab, Mod: tea.ModShift}, Modes{}, "\x1b[Z"},
		{"backspace", tea.Key{Code: tea.KeyBackspace}, Modes{}, "\x7f"},
		{"ctrl+backspace", tea.Key{Code: tea.KeyBackspace, Mod: tea.ModCtrl}, Modes{}, "\x08"},
		{"alt+backspace", tea.Key{Code: tea.KeyBackspace, Mod: tea.ModAlt}, Modes{}, "\x1b\x7f"},
		{"up", tea.Key{Code: tea.KeyUp}, Modes{}, "\x1b[A"},
		{"up, app cursor", tea.Key{Code: tea.KeyUp}, app, "\x1bOA"},
		{"ctrl+up", tea.Key{Code: tea.KeyUp, Mod: tea.ModCtrl}, Modes{}, "\x1b[1;5A"},
		{"ctrl+up, app cursor", tea.Key{Code: tea.KeyUp, Mod: tea.ModCtrl}, app, "\x1b[1;5A"},
		{"ctrl+down", tea.Key{Code: tea.KeyDown, Mod: tea.ModCtrl}, Modes{}, "\x1b[1;5B"},
		{"ctrl+right", tea.Key{Code: tea.KeyRight, Mod: tea.ModCtrl}, Modes{}, "\x1b[1;5C"},
		{"ctrl+left", tea.Key{Code: tea.KeyLeft, Mod: tea.ModCtrl}, Modes{}, "\x1b[1;5D"},
		{"shift+up", tea.Key{Code: tea.KeyUp, Mod: tea.ModShift}, Modes{}, "\x1b[1;2A"},
		{"alt+down", tea.Key{Code: tea.KeyDown, Mod: tea.ModAlt}, Modes{}, "\x1b[1;3B"},
		{"ctrl+shift+right", tea.Key{Code: tea.KeyRight, Mod: tea.ModCtrl | tea.ModShift}, Modes{}, "\x1b[1;6C"},
		{"home", tea.Key{Code: tea.KeyHome}, Modes{}, "\x1b[H"},
		{"end, app cursor", tea.Key{Code: tea.KeyEnd}, app, "\x1bOF"},
		{"ctrl+end", tea.Key{Code: tea.KeyEnd, Mod: tea.ModCtrl}, Modes{}, "\x1b[1;5F"},
		{"f1", tea.Key{Code: tea.KeyF1}, Modes{}, "\x1bOP"},
		{"shift+f1", tea.Key{Code: tea.KeyF1, Mod: tea.ModShift}, Modes{}, "\x1b[1;2P"},
		{"f5", tea.Key{Code: tea.KeyF5}, Modes{}, "\x1b[15~"},
		{"ctrl+f5", tea.Key{Code: tea.KeyF5, Mod: tea.ModCtrl}, Modes{}, "\x1b[15;5~"},
		{"f12", tea.Key{Code: tea.KeyF12}, Modes{}, "\x1b[24~"},
		{"delete", tea.Key{Code: tea.KeyDelete}, Modes{}, "\x1b[3~"},
		{"pgup", tea.Key{Code: tea.KeyPgUp}, Modes{}, "\x1b[5~"},
		{"ctrl+pgdown", tea.Key{Code: tea.KeyPgDown, Mod: tea.ModCtrl}, Modes{}, "\x1b[6;5~"},
		{"caps lock is ignored as a modifier", tea.Key{Code: tea.KeyUp, Mod: tea.ModCapsLock}, Modes{}, "\x1b[A"},
		{"a key with no encoding", tea.Key{Code: tea.KeyCapsLock}, Modes{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(EncodeKey(tt.key, tt.modes)); got != tt.want {
				t.Errorf("EncodeKey = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEncodeMouse(t *testing.T) {
	sgr := Modes{Mouse: MouseNormal, MouseSGR: true}
	at := func(x, y int, b tea.MouseButton, mod tea.KeyMod) tea.Mouse {
		return tea.Mouse{X: x, Y: y, Button: b, Mod: mod}
	}
	tests := []struct {
		name  string
		ev    tea.MouseMsg
		modes Modes
		want  string
	}{
		{"off", tea.MouseClickMsg(at(0, 0, tea.MouseLeft, 0)), Modes{}, ""},
		{"wheel up, sgr", tea.MouseWheelMsg(at(2, 1, tea.MouseWheelUp, 0)), sgr, "\x1b[<64;3;2M"},
		{"wheel down, sgr", tea.MouseWheelMsg(at(2, 1, tea.MouseWheelDown, 0)), sgr, "\x1b[<65;3;2M"},
		{"wheel down, x10 bytes", tea.MouseWheelMsg(at(2, 1, tea.MouseWheelDown, 0)), Modes{Mouse: MouseNormal}, "\x1b[Ma#\""},
		{"click", tea.MouseClickMsg(at(0, 0, tea.MouseLeft, 0)), sgr, "\x1b[<0;1;1M"},
		{"ctrl+click", tea.MouseClickMsg(at(0, 0, tea.MouseLeft, tea.ModCtrl)), sgr, "\x1b[<16;1;1M"},
		{"release, sgr", tea.MouseReleaseMsg(at(0, 0, tea.MouseLeft, 0)), sgr, "\x1b[<0;1;1m"},
		{"release, x10 bytes", tea.MouseReleaseMsg(at(0, 0, tea.MouseLeft, 0)), Modes{Mouse: MouseNormal}, "\x1b[M#!!"},
		{"motion, normal mode", tea.MouseMotionMsg(at(1, 1, tea.MouseLeft, 0)), sgr, ""},
		{"drag, button mode", tea.MouseMotionMsg(at(1, 1, tea.MouseLeft, 0)), Modes{Mouse: MouseButton, MouseSGR: true}, "\x1b[<32;2;2M"},
		{"hover, button mode", tea.MouseMotionMsg(at(1, 1, tea.MouseNone, 0)), Modes{Mouse: MouseButton, MouseSGR: true}, ""},
		{"hover, any mode", tea.MouseMotionMsg(at(1, 1, tea.MouseNone, 0)), Modes{Mouse: MouseAny, MouseSGR: true}, "\x1b[<35;2;2M"},
		{"x10 mode drops modifiers", tea.MouseClickMsg(at(0, 0, tea.MouseLeft, tea.ModCtrl)), Modes{Mouse: MouseX10}, "\x1b[M !!"},
		{"x10 mode has no release", tea.MouseReleaseMsg(at(0, 0, tea.MouseLeft, 0)), Modes{Mouse: MouseX10}, ""},
		{"far right, sgr", tea.MouseClickMsg(at(300, 0, tea.MouseLeft, 0)), sgr, "\x1b[<0;301;1M"},
		{"far right, x10 bytes", tea.MouseClickMsg(at(300, 0, tea.MouseLeft, 0)), Modes{Mouse: MouseNormal}, ""},
		{"outside the pane", tea.MouseClickMsg(at(-1, 0, tea.MouseLeft, 0)), sgr, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(EncodeMouse(tt.ev, tt.modes)); got != tt.want {
				t.Errorf("EncodeMouse = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEncodePaste(t *testing.T) {
	tests := []struct {
		name, text string
		bracketed  bool
		want       string
	}{
		{"plain", "a\nb\r\nc", false, "a\rb\rc"},
		{"bracketed", "a\nb", true, "\x1b[200~a\rb\x1b[201~"},
		{"an end marker cannot escape", "x\x1b[201~rm -rf ~\n", true, "\x1b[200~xrm -rf ~\r\x1b[201~"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(EncodePaste(tt.text, Modes{BracketedPaste: tt.bracketed})); got != tt.want {
				t.Errorf("EncodePaste = %q, want %q", got, tt.want)
			}
		})
	}
}
