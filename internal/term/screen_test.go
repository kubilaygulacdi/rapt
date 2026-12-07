package term

import (
	"bytes"
	"cmp"
	"fmt"
	"image/color"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// A fixture is a byte stream in steps. After each step the emulator's screen
// is compared with a hand-checked golden (if the step has one) and, in the
// oracle test, with tmux's screen for the same bytes.
type fixture struct {
	name       string
	cols, rows int
	steps      []step
}

type step struct {
	resize   [2]int // cols, rows: resize before data (zero: none)
	data     string
	want     string // golden dump; "" checks only the invariants
	noOracle string // why tmux is not compared here
	knownBug string // an upstream x/vt issue that makes this step fail
}

const reflow = "tmux reflows on resize, x/vt does not; the app redraws next"

var fixtures = []fixture{
	{name: "sgr", cols: 24, rows: 4, steps: []step{{
		data: "\x1b[31mred\x1b[0m \x1b[1;4mbu\x1b[0m \x1b[7mrev\x1b[0m\r\n" +
			"\x1b[38;5;208mor\x1b[48;5;27mbg\x1b[0m\r\n" +
			"\x1b[38;2;10;20;30mtc\x1b[48;2;200;100;0mtb\x1b[0m\r\n" +
			"\x1b[92mbright\x1b[39m \x1b[3mit\x1b[23m \x1b[2mdim\x1b[22m \x1b[9mst\x1b[29m",
		want: `|red bu rev|
|orbg|
|tctb|
|bright it dim st|
cursor 16,3
r0 0-2 fg=c1
r0 4-5 bu
r0 7-9 r
r1 0-1 fg=c208
r1 2-3 fg=c208 bg=c27
r2 0-1 fg=#0a141e
r2 2-3 fg=#0a141e bg=#c86400
r3 0-5 fg=c10
r3 7-8 i
r3 10-12 f
r3 14-15 s`,
	}}},
	{name: "cursor-erase", cols: 12, rows: 5, steps: []step{{
		data: "abcdefghij\r\nklmnopqrst\r\nuvwxyz" +
			"\x1b[1;3HXY" + // CUP, overwrite
			"\x1b[2;5H\x1b[K" + // EL 0
			"\x1b[3;3H\x1b[1K" + // EL 1, inclusive
			"\x1b[5;1Hbottom" +
			"\x1b[1;1H\x1b[2P" + // DCH
			"\x1b[2;2H\x1b[2@" + // ICH
			"\x1b[4;1Hfour\x1b[1;3H\x1b[2X" + // ECH
			"\x1b[2;1H\x1b[L" + // IL pushes "bottom" off
			"\x1b[4;1H\x1b[M" + // DL
			"\x1b[5;3Hend\x1b[5;4H\x1b[J", // ED 0
		want: `|XY  ghij|
||
|k  lmn|
|four|
|  e|
cursor 3,4`,
	}}},
	{name: "scroll-region", cols: 10, rows: 6, steps: []step{{
		data: "1\r\n2\r\n3\r\n4\r\n5\r\n6" +
			"\x1b[2;4r" + // region rows 2-4, cursor home
			"\x1b[4;1H\nx" + // LF at the bottom margin scrolls the region up
			"\x1b[2;1H\x1bMy" + // RI at the top margin scrolls it down
			"\x1b[S" + // SU inside the region
			"\x1b[r", // reset, cursor home
		want: `|1|
|3|
|4|
||
|5|
|6|
cursor 0,0`,
	}}},
	{name: "wrap", cols: 10, rows: 4, steps: []step{{
		data: "0123456789\r\nabcdefghijKLM\x1b[3;9Hwxyz",
		want: `|0123456789|
|abcdefghij|
|KLM     wx|
|yz|
cursor 2,3`,
	}}},
	{name: "altscreen", cols: 20, rows: 4, steps: []step{
		{data: "main text\r\nline 2"},
		{data: "\x1b[?1049h\x1b[H\x1b[2Jalt one\x1b[3;5H\x1b[1malt bold\x1b[m", want: `|alt one|
||
|    alt bold|
||
cursor 12,2 alt
r2 4-11 b`},
		{data: "\x1b[?1049l", want: `|main text|
|line 2|
||
||
cursor 6,1`},
	}},
	{name: "wide", cols: 10, rows: 2, steps: []step{
		{data: "漢字ab\x1b[1;8H😀x\r\n", want: `|漢字ab 😀x|
||
cursor 0,1`},
		// Overwriting half of a wide rune blanks the other half, as in
		// xterm and Ghostty.
		{data: "\x1b[1;2HZ", want: `| Z字ab 😀x|
||
cursor 2,0`, noOracle: "tmux 3.4 keeps the left half of an overwritten wide rune"},
	}},
	{name: "wide-at-margin", cols: 10, rows: 3, steps: []step{
		// A wide rune with one column left wraps whole to the next row.
		{data: "123456789漢", want: `|123456789|
|漢|
||
cursor 2,1`, knownBug: "x/vt#975 (closed upstream, still in v0.1.0)"},
	}},
	{name: "resize", cols: 20, rows: 5, steps: []step{
		{data: "line one\r\nline two\r\nprompt$ ", want: `|line one|
|line two|
|prompt$|
||
||
cursor 8,2`},
		{resize: [2]int{12, 3}, noOracle: reflow},
		{data: "\x1b[H\x1b[2Jline two\r\nprompt$ ", want: `|line two|
|prompt$|
||
cursor 8,1`},
		{resize: [2]int{30, 6}, noOracle: reflow},
		{data: "\x1b[H\x1b[2Jline one\r\nline two\r\nprompt$ wide", want: `|line one|
|line two|
|prompt$ wide|
||
||
||
cursor 12,2`},
	}},
	{name: "resize-alt", cols: 20, rows: 6, steps: []step{
		{data: "\x1b[?1049h\x1b[1;1Htop\x1b[6;17Hend", want: `|top|
||
||
||
||
|                end|
cursor 19,5 alt`},
		{resize: [2]int{10, 3}, noOracle: reflow},
		{data: "\x1b[H\x1b[2Jsmall\x1b[3;8Hok", want: `|small|
||
|       ok|
cursor 9,2 alt`},
		{resize: [2]int{25, 8}, noOracle: reflow},
		{data: "\x1b[H\x1b[2Jbig\x1b[8;1Hlast", want: `|big|
||
||
||
||
||
||
|last|
cursor 4,7 alt`},
		{data: "\x1b[?1049l", want: strings.Repeat("||\n", 8) + "cursor 0,0"},
	}},
	{name: "shrink-keeps-cursor-row", cols: 20, rows: 6, steps: []step{
		{data: "one\r\ntwo\r\nthree\r\nfour\r\nfive\r\n$ "},
		// xterm and tmux scroll the top rows into the scrollback so the
		// cursor row stays on screen; a program then redraws relative to it.
		{resize: [2]int{20, 3}, data: "\r\x1b[K$ ok", want: `|four|
|five|
|$ ok|
cursor 4,2`, knownBug: "x/vt#1013"},
	}},
}

func TestGolden(t *testing.T) {
	for _, f := range fixtures {
		t.Run(f.name, func(t *testing.T) {
			e := NewVT(f.cols, f.rows, io.Discard)
			defer e.Close()
			for i, st := range f.steps {
				if st.resize[0] > 0 {
					e.Resize(st.resize[0], st.resize[1])
				}
				_, _ = e.Write([]byte(st.data))
				checkInvariants(t, e, i)
				if st.want == "" {
					continue
				}
				got := dumpEmulator(e)
				switch {
				case got == st.want && st.knownBug != "":
					t.Errorf("step %d matches although marked %s: drop the mark", i, st.knownBug)
				case got != st.want && st.knownBug != "":
					t.Logf("step %d: known bug %s, got:\n%s\nwant:\n%s", i, st.knownBug, got, st.want)
				case got != st.want:
					t.Errorf("step %d screen:\n%s\nwant:\n%s", i, got, st.want)
				}
			}
		})
	}
}

func checkInvariants(t *testing.T, e Emulator, i int) {
	t.Helper()
	if err := e.Err(); err != nil {
		t.Fatalf("step %d: %v", i, err)
	}
	cols, rows := e.Size()
	if c := e.Cursor(); c.X < 0 || c.X >= cols || c.Y < 0 || c.Y >= rows {
		t.Errorf("step %d: cursor %d,%d outside %dx%d", i, c.X, c.Y, cols, rows)
	}
	for y := range rows {
		if w := lineWidth(e.Line(y)); w != cols {
			t.Errorf("step %d: row %d is %d columns wide, want %d", i, y, w, cols)
		}
	}
}

func lineWidth(cells []Cell) (w int) {
	for _, c := range cells {
		w += max(c.Width, 0)
	}
	return w
}

// dumpEmulator renders e's screen in the golden format.
func dumpEmulator(e Emulator) string {
	_, rows := e.Size()
	var grid [][]Cell
	for y := range rows {
		var row []Cell
		for _, c := range e.Line(y) {
			if c.Width > 0 {
				row = append(row, c)
			}
		}
		grid = append(grid, row)
	}
	return dump(grid, e.Cursor(), e.Modes().AltScreen)
}

// dump is the golden format: each row's graphemes between bars with
// trailing blanks trimmed, the cursor, then every styled run as
// "r<row> <first>-<last> <attrs> fg=… bg=…", counted in graphemes.
func dump(grid [][]Cell, c Cursor, alt bool) string {
	var b, styles strings.Builder
	for y, row := range grid {
		n := len(row)
		for n > 0 && blank(row[n-1]) {
			n--
		}
		b.WriteByte('|')
		for _, c := range row[:n] {
			b.WriteString(cmp.Or(c.Content, " "))
		}
		b.WriteString("|\n")
		for x := 0; x < n; {
			s, end := style(row[x]), x+1
			for end < n && style(row[end]) == s {
				end++
			}
			if s != "" {
				fmt.Fprintf(&styles, "\nr%d %d-%d %s", y, x, end-1, s)
			}
			x = end
		}
	}
	fmt.Fprintf(&b, "cursor %d,%d", c.X, c.Y)
	if !c.Visible {
		b.WriteString(" hidden")
	}
	if alt {
		b.WriteString(" alt")
	}
	return b.String() + styles.String()
}

func blank(c Cell) bool {
	return strings.TrimSpace(c.Content) == "" && c.Bg == nil && c.Attrs&(Reverse|Underline|Strike) == 0
}

func style(c Cell) string {
	var parts []string
	var attrs string
	for i, letter := range "bfiukrhs" {
		if c.Attrs&(1<<i) != 0 {
			attrs += string(letter)
		}
	}
	if attrs != "" {
		parts = append(parts, attrs)
	}
	if c.Fg != nil {
		parts = append(parts, "fg="+colorName(c.Fg))
	}
	if c.Bg != nil {
		parts = append(parts, "bg="+colorName(c.Bg))
	}
	return strings.Join(parts, " ")
}

func colorName(c color.Color) string {
	switch c := c.(type) {
	case ansi.BasicColor:
		return fmt.Sprintf("c%d", c)
	case ansi.IndexedColor:
		return fmt.Sprintf("c%d", c)
	}
	r, g, b, _ := c.RGBA()
	return fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
}

// TestOracleTmux replays every fixture into a detached tmux session of the
// same size and compares tmux's screen with the emulator's after each step.
func TestOracleTmux(t *testing.T) {
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is not on PATH, so the tmux oracle is skipped; TestGolden checks the same fixtures against hand-checked screens")
	}
	for _, f := range fixtures {
		t.Run(f.name, func(t *testing.T) { oracle(t, tmux, f) })
	}
}

func oracle(t *testing.T, tmuxPath string, f fixture) {
	dir := t.TempDir()
	tmux := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(tmuxPath, append([]string{"-u", "-S", filepath.Join(dir, "sock"), "-f", os.DevNull}, args...)...)
		cmd.Env = append(os.Environ(), "TMUX=", "TERM=xterm-256color")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	// The pane runs a script that cats one step's bytes, marks it done and
	// waits for the go-ahead, so each checkpoint sees exactly its prefix.
	for i, st := range f.steps {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("part%d", i)), []byte(st.data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `stty -opost -echo; i=0
while [ -e "part$i" ]; do cat "part$i"; touch "done$i"
  while [ ! -e "go$i" ]; do sleep 0.01; done; i=$((i+1)); done
exec sleep 600`
	if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	tmux("new-session", "-d", "-s", "o", "-c", dir, "-x", strconv.Itoa(f.cols), "-y", strconv.Itoa(f.rows), "sh run.sh")
	t.Cleanup(func() { _ = exec.Command(tmuxPath, "-S", filepath.Join(dir, "sock"), "kill-server").Run() })
	if got, want := strings.TrimSpace(tmux("display", "-p", "-t", "o", "#{pane_width}x#{pane_height}")), fmt.Sprintf("%dx%d", f.cols, f.rows); got != want {
		t.Fatalf("tmux pane is %s, want %s", got, want)
	}

	e := NewVT(f.cols, f.rows, io.Discard)
	defer e.Close()
	for i, st := range f.steps {
		if st.resize[0] > 0 {
			tmux("resize-window", "-t", "o", "-x", strconv.Itoa(st.resize[0]), "-y", strconv.Itoa(st.resize[1]))
			e.Resize(st.resize[0], st.resize[1])
		}
		if i > 0 {
			touch(t, filepath.Join(dir, fmt.Sprintf("go%d", i-1)))
		}
		_, _ = e.Write([]byte(st.data))
		waitFile(t, filepath.Join(dir, fmt.Sprintf("done%d", i)))
		var got string
		for prev, deadline := "", time.Now().Add(5*time.Second); time.Now().Before(deadline); prev = got {
			time.Sleep(30 * time.Millisecond)
			got = tmuxDump(tmux("capture-pane", "-p", "-e", "-t", "o"), tmux("display", "-p", "-t", "o", "#{cursor_x} #{cursor_y} #{cursor_flag} #{alternate_on}"))
			if got == prev {
				break
			}
		}
		if st.noOracle != "" {
			continue
		}
		if st.want != "" && got != st.want {
			t.Errorf("step %d: tmux disagrees with the golden\ntmux:\n%s\ngolden:\n%s", i, got, st.want)
		}
		if emu := dumpEmulator(e); got != emu && st.knownBug == "" {
			t.Errorf("step %d: tmux and the emulator differ\ntmux:\n%s\nemulator:\n%s", i, got, emu)
		}
	}
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	t.Fatalf("tmux pane never wrote %s", filepath.Base(path))
}

// tmuxDump parses `capture-pane -p -e` output and `display` cursor fields
// into the golden format. The SGR state carries across lines, as tmux
// writes it.
func tmuxDump(capture, cursor string) string {
	var grid [][]Cell
	var st Cell
	for _, line := range strings.Split(strings.TrimSuffix(capture, "\n"), "\n") {
		var row []Cell
		for i := 0; i < len(line); {
			if strings.HasPrefix(line[i:], "\x1b[") {
				j := i + 2
				for j < len(line) && (line[j] < 0x40 || line[j] > 0x7e) {
					j++
				}
				if j < len(line) && line[j] == 'm' {
					applySGR(&st, line[i+2:j])
				}
				i = j + 1
				continue
			}
			if strings.HasPrefix(line[i:], "\x1b]") { // OSC (hyperlinks): skip to ST
				j := strings.Index(line[i:], "\x1b\\")
				if j < 0 {
					break
				}
				i += j + 2
				continue
			}
			r, n := utf8.DecodeRuneInString(line[i:])
			i += n
			if len(row) > 0 && (unicode.Is(unicode.Mn, r) || r == 0x200d || unicode.Is(unicode.Variation_Selector, r)) {
				row[len(row)-1].Content += string(r)
				continue
			}
			c := st
			c.Content, c.Width = string(r), 1
			row = append(row, c)
		}
		grid = append(grid, row)
	}
	var c Cursor
	var flag, alt int
	_, _ = fmt.Sscanf(cursor, "%d %d %d %d", &c.X, &c.Y, &flag, &alt)
	c.Visible = flag == 1
	return dump(grid, c, alt == 1)
}

func applySGR(st *Cell, params string) {
	ps := strings.Split(params, ";")
	for i := 0; i < len(ps); i++ {
		sub := strings.Split(ps[i], ":")
		n, _ := strconv.Atoi(sub[0])
		switch {
		case n == 0:
			*st = Cell{}
		case n >= 1 && n <= 9 && n != 6:
			bit := map[int]Attr{1: Bold, 2: Faint, 3: Italic, 4: Underline, 5: Blink, 7: Reverse, 8: Conceal, 9: Strike}[n]
			if n == 4 && len(sub) > 1 && sub[1] == "0" {
				st.Attrs &^= Underline
			} else {
				st.Attrs |= bit
			}
		case n == 22:
			st.Attrs &^= Bold | Faint
		case n >= 23 && n <= 29:
			st.Attrs &^= map[int]Attr{23: Italic, 24: Underline, 25: Blink, 27: Reverse, 28: Conceal, 29: Strike}[n]
		case n >= 30 && n <= 37:
			st.Fg = ansi.BasicColor(n - 30)
		case n >= 90 && n <= 97:
			st.Fg = ansi.BasicColor(n - 90 + 8)
		case n >= 40 && n <= 47:
			st.Bg = ansi.BasicColor(n - 40)
		case n >= 100 && n <= 107:
			st.Bg = ansi.BasicColor(n - 100 + 8)
		case n == 39:
			st.Fg = nil
		case n == 49:
			st.Bg = nil
		case n == 38 || n == 48:
			args := sub[1:]
			if len(args) == 0 { // semicolon form: the arguments follow
				k := 2
				if i+1 < len(ps) && ps[i+1] == "2" {
					k = 4
				}
				args = ps[i+1 : min(i+1+k, len(ps))]
				i += len(args)
			} else if args[0] == "2" && len(args) == 5 { // 38:2::r:g:b
				args = append(args[:1], args[2:]...)
			}
			var c color.Color
			switch v := atoi(args); {
			case len(v) == 2 && v[0] == 5:
				c = ansi.IndexedColor(v[1])
			case len(v) == 4 && v[0] == 2:
				c = color.RGBA{uint8(v[1]), uint8(v[2]), uint8(v[3]), 0xff}
			}
			if n == 38 {
				st.Fg = c
			} else {
				st.Bg = c
			}
		}
	}
}

func atoi(ss []string) []int {
	out := make([]int, len(ss))
	for i, s := range ss {
		out[i], _ = strconv.Atoi(s)
	}
	return out
}

// claudeFrames is a synthetic stream shaped like Claude Code streaming an
// answer: at 30 frames a second, Ink-style erase of the live region (EL and
// CUU per line), the answer so far word-wrapped with bold and code spans, a
// coloured spinner line and a boxed prompt; every finished paragraph goes
// to static output above and scrolls.
func claudeFrames(frames, cols int) [][]byte {
	words := strings.Fields("the refund webhook retries with backoff so core-api must accept duplicate deliveries and answer 200 once the event id is stored in `refunds.events` **before** it enqueues the job")
	var out [][]byte
	var para []string
	live := 0
	for f := range frames {
		var b bytes.Buffer
		if f == 0 {
			b.WriteString("\x1b[?25l")
		}
		for i := range live {
			b.WriteString("\x1b[2K")
			if i < live-1 {
				b.WriteString("\x1b[1A")
			}
		}
		b.WriteString("\x1b[G")
		para = append(para, words[f%len(words)], words[(f*7)%len(words)])
		text := wrap(para, cols-4)
		if len(para) > 150 {
			b.WriteString(strings.Join(text, "\r\n") + "\r\n\r\n")
			para, text = nil, nil
		}
		lines := append(text, "",
			fmt.Sprintf("\x1b[38;5;174m%c\x1b[39m Thinking… \x1b[2m(%ds · ↑ %d tokens · esc to interrupt)\x1b[22m", []rune("✻✽✶✳")[f%4], f/30, f*3),
			"",
			"\x1b[2m╭"+strings.Repeat("─", cols-2)+"╮\x1b[22m",
			"\x1b[2m│\x1b[22m > "+strings.Repeat(" ", cols-5)+"\x1b[2m│\x1b[22m",
			"\x1b[2m╰"+strings.Repeat("─", cols-2)+"╯\x1b[22m",
			"  \x1b[2m? for shortcuts\x1b[22m")
		b.WriteString(strings.Join(lines, "\r\n"))
		live = len(lines)
		out = append(out, b.Bytes())
	}
	return out
}

func wrap(words []string, width int) []string {
	var lines []string
	line := "⏺"
	for _, w := range words {
		switch {
		case strings.HasPrefix(w, "**"):
			w = "\x1b[1m" + strings.Trim(w, "*") + "\x1b[22m"
		case strings.HasPrefix(w, "`"):
			w = "\x1b[38;5;153m" + strings.Trim(w, "`") + "\x1b[39m"
		}
		if utf8.RuneCountInString(ansi.Strip(line))+1+utf8.RuneCountInString(ansi.Strip(w)) > width {
			lines, line = append(lines, line), " "
		}
		line += " " + w
	}
	return append(lines, line)
}

// BenchmarkReplay replays one minute of the Claude-like stream at 120×40 and
// reports how many times faster than real time the emulator parses it.
func BenchmarkReplay(b *testing.B) {
	const fps, frames = 30, 1800
	stream := claudeFrames(frames, 120)
	n := 0
	for _, f := range stream {
		n += len(f)
	}
	b.SetBytes(int64(n))
	for b.Loop() {
		e := NewVT(120, 40, io.Discard)
		for _, f := range stream {
			_, _ = e.Write(f)
		}
		if err := e.Err(); err != nil {
			b.Fatal(err)
		}
		_ = e.Close()
	}
	perRun := b.Elapsed().Seconds() / float64(b.N)
	b.ReportMetric(float64(frames)/fps/perRun, "x-realtime")
}
