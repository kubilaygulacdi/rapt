package chime

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"sync"
	"testing"
	"time"
)

// TestWAV: a canonical 16-bit mono 44.1 kHz WAVE, soft (at most peak of
// full scale), silent at its ends, the same bytes each time.
func TestWAV(t *testing.T) {
	b := WAV()
	if !bytes.Equal(b, encode(samples())) {
		t.Fatal("not the same twice")
	}
	le := binary.LittleEndian
	for _, c := range []struct {
		name string
		ok   bool
	}{
		{"RIFF", string(b[0:4]) == "RIFF" && int(le.Uint32(b[4:])) == len(b)-8},
		{"WAVE fmt", string(b[8:16]) == "WAVEfmt " && le.Uint32(b[16:]) == 16},
		{"PCM mono", le.Uint16(b[20:]) == 1 && le.Uint16(b[22:]) == 1},
		{"rate", le.Uint32(b[24:]) == Rate && le.Uint32(b[28:]) == 2*Rate},
		{"16 bit", le.Uint16(b[32:]) == 2 && le.Uint16(b[34:]) == 16},
		{"data", string(b[36:40]) == "data" && int(le.Uint32(b[40:])) == len(b)-44},
		{"short", len(b)-44 == 2*int(length*Rate)},
	} {
		if !c.ok {
			t.Errorf("header: %s", c.name)
		}
	}
	s := samples()
	top := 0
	for _, v := range s {
		top = max(top, abs(int(v)))
	}
	if want := int(math.Round(peak * math.MaxInt16)); top != want {
		t.Errorf("peak %d, want %d", top, want)
	}
	if abs(int(s[0])) > 0 || abs(int(s[len(s)-1])) > 100 {
		t.Errorf("ends at %d and %d, want silence", s[0], s[len(s)-1])
	}
}

// TestMotif: three notes, one after the other: in the 80 ms after each
// starts, its pitch is the strongest of the three.
func TestMotif(t *testing.T) {
	s := samples()
	for i, n := range notes {
		from := int((n.at + 0.01) * Rate)
		win := s[from : from+int(0.08*Rate)]
		for j, o := range notes {
			if j != i && power(win, o.freq) >= power(win, n.freq) {
				t.Errorf("note %d (%.0f Hz): %.0f Hz is as strong", i, n.freq, o.freq)
			}
		}
	}
}

// power is the Goertzel power of s at freq.
func power(s []int16, freq float64) float64 {
	c := 2 * math.Cos(2*math.Pi*freq/Rate)
	var a, b float64
	for _, v := range s {
		a, b = float64(v)+c*a-b, a
	}
	return a*a + b*b - c*a*b
}

func abs(v int) int { return max(v, -v) }

// fake is a Way that records its plays; fail fails to begin, broke fails
// while playing, and hold keeps it playing until released. All fakes
// count, in playing, how many of them play at once.
type fake struct {
	mu          sync.Mutex
	plays       int
	fail, broke bool
	hold        chan struct{}
}

var (
	playing      sync.Mutex
	inPlay, most int
)

func overlap(d int) {
	playing.Lock()
	defer playing.Unlock()
	inPlay += d
	most = max(most, inPlay)
}

func (f *fake) way(ctx context.Context, wav []byte) (func() error, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("cannot begin")
	}
	if len(wav) == 0 {
		return nil, errors.New("no sound")
	}
	f.plays++
	hold, broke := f.hold, f.broke
	return func() error {
		overlap(1)
		defer overlap(-1)
		if hold != nil {
			select {
			case <-hold:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if broke {
			return errors.New("no audio device")
		}
		return nil
	}, nil
}

// TestRing: one chime per new batch; within the cooldown or while one
// plays, silence that still stands for the bell; a way that cannot begin
// is skipped at once, one that fails while playing from the next ring;
// none left (or none at all) leaves the bell to the caller.
func TestRing(t *testing.T) {
	clock := time.Unix(1e9, 0)
	at := func(p *Player) *Player { p.now = func() time.Time { return clock }; return p }

	t.Run("cooldown", func(t *testing.T) {
		f := &fake{}
		p := at(New(f.way))
		for _, c := range []struct {
			after time.Duration
			want  bool
			plays int
		}{
			{0, true, 1},
			{time.Second, true, 1},            // in the cooldown: silent, no bell
			{Cooldown - 1, true, 1},           // still
			{Cooldown, true, 2},               // a new batch, after it
			{Cooldown + time.Second, true, 2}, // its own cooldown
		} {
			clock = time.Unix(1e9, 0).Add(c.after)
			got := p.Ring()
			p.Wait()
			if got != c.want || f.plays != c.plays {
				t.Errorf("after %v: %v with %d plays, want %v with %d", c.after, got, f.plays, c.want, c.plays)
			}
		}
	})

	t.Run("one at a time", func(t *testing.T) {
		f := &fake{hold: make(chan struct{})}
		p := New(f.way)
		p.Ring()
		p.now = func() time.Time { return time.Now().Add(time.Hour) } // past the cooldown
		if !p.Ring() || f.plays != 1 {
			t.Errorf("while one plays: %d plays, want 1", f.plays)
		}
		close(f.hold)
		p.Wait()
		if !p.Ring() || f.plays != 2 {
			t.Errorf("after it: %d plays, want 2", f.plays)
		}
		p.Wait()
	})

	t.Run("fallback", func(t *testing.T) {
		// One that can't begin, one that begins and fails (PipeWire's
		// player with PipeWire down), one that works: the first chime
		// still plays, through the third, after the second, never both.
		cannot, broke, works := &fake{fail: true}, &fake{broke: true, hold: make(chan struct{})}, &fake{}
		close(broke.hold)
		p := New(cannot.way, broke.way, works.way)
		later := time.Now()
		p.now = func() time.Time { later = later.Add(Cooldown); return later }
		most = 0
		for i := range 3 {
			if !p.Ring() {
				t.Fatalf("ring %d: no chime", i)
			}
			p.Wait()
			if works.plays != i+1 {
				t.Errorf("ring %d: %d plays by the way that works, want %d", i, works.plays, i+1)
			}
		}
		if broke.plays != 1 || cannot.plays != 0 || most != 1 {
			t.Errorf("plays %d %d, %d at once; want 0 1, 1", cannot.plays, broke.plays, most)
		}
	})

	t.Run("all fail while playing", func(t *testing.T) {
		// That chime is lost; the next notification rings the bell.
		a, b := &fake{broke: true}, &fake{broke: true}
		p := New(a.way, b.way)
		later := time.Now()
		p.now = func() time.Time { later = later.Add(Cooldown); return later }
		if !p.Ring() {
			t.Fatal("no chime begun")
		}
		p.Wait()
		if a.plays != 1 || b.plays != 1 {
			t.Errorf("plays %d %d, want 1 1", a.plays, b.plays)
		}
		if p.Ring() {
			t.Error("none left: no bell")
		}
	})

	t.Run("a stuck way", func(t *testing.T) {
		// Stopped at its context's end, then the next for the same chime.
		stuck, works := &fake{hold: make(chan struct{})}, &fake{}
		var deadline bool
		p := New(func(ctx context.Context, wav []byte) (func() error, error) {
			_, deadline = ctx.Deadline()
			c, cancel := context.WithCancel(ctx)
			cancel() // as if Limit passed
			return stuck.way(c, wav)
		}, works.way)
		p.Ring()
		p.Wait()
		if !deadline || stuck.plays != 1 || works.plays != 1 {
			t.Errorf("deadline %v, plays %d %d; want true, 1 1", deadline, stuck.plays, works.plays)
		}
	})

	t.Run("no way", func(t *testing.T) {
		for _, p := range []*Player{nil, New(), New((&fake{fail: true}).way)} {
			if p.Ring() {
				t.Errorf("%v: a chime with no way", p)
			}
		}
		f := &fake{broke: true}
		p := New(f.way)
		p.Ring()
		p.Wait()
		p.now = func() time.Time { return time.Now().Add(Cooldown) }
		if p.Ring() {
			t.Error("its only way broke: still a chime")
		}
	})
}

// TestBounded: a call's own error when it returns first; ctx's when ctx
// ends first, as for a PlaySound stuck in a hung audio driver, which goes
// on alone; a Player whose only way that is then rings the bell.
func TestBounded(t *testing.T) {
	if err := bounded(context.Background(), func() error { return errors.New("failed") }); err == nil || err.Error() != "failed" {
		t.Errorf("returned first: %v", err)
	}
	hung := make(chan struct{})
	defer close(hung)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := bounded(ctx, func() error { <-hung; return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("hung: %v", err)
	}
	calls := 0
	p := New(func(ctx context.Context, wav []byte) (func() error, error) {
		calls++
		c, cancel := context.WithCancel(ctx)
		cancel() // as if Limit passed
		return func() error { return bounded(c, func() error { <-hung; return nil }) }, nil
	})
	if !p.Ring() {
		t.Fatal("no chime begun")
	}
	p.Wait()
	p.now = func() time.Time { return time.Now().Add(Cooldown) }
	if p.Ring() || calls != 1 {
		t.Errorf("after a hung way: a chime, %d calls; want the bell, 1", calls)
	}
}
