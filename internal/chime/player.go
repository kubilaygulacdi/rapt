package chime

import (
	"context"
	"sync"
	"time"
)

// A Way plays wav to its end through something the system has, an audio
// player or an OS call. It returns at once, as only wait blocks: err if
// it cannot begin, else wait, which blocks until the sound ended (an
// error if it failed) and must return once ctx is done, with an error,
// whether or not what plays could be stopped.
type Way func(ctx context.Context, wav []byte) (wait func() error, err error)

// Cooldown is how long after a chime another one stays silent; Limit is
// how long each way may play, from its start, before it is stopped or
// given up on and the next is tried: per way, not for the whole chime.
const (
	Cooldown = 10 * time.Second
	Limit    = 5 * time.Second
)

// Player plays the chime through the first of its ways that works. A way
// that fails once is not tried again, but the next is, for the same
// chime. The zero Player and a nil one have no way.
type Player struct {
	ways []Way
	now  func() time.Time
	mu   sync.Mutex
	bad  map[int]bool
	busy bool
	last time.Time // when the last chime started
	wg   sync.WaitGroup
}

// New is a Player with these ways, the first that works used.
func New(ways ...Way) *Player { return &Player{ways: ways, now: time.Now} }

// Ring starts the chime off the caller's goroutine, unless one plays now
// or one started less than Cooldown ago, and reports whether the chime
// stands for this notification's sound, played now or just before: false
// when no way works, for the caller to ring the bell instead. A way that
// cannot begin, fails while it plays or outlasts Limit is dropped, and the
// next is tried for the same chime, in the background, one at a time.
func (p *Player) Ring() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if p.busy || !p.last.IsZero() && now.Sub(p.last) < Cooldown {
		return p.usable()
	}
	i, wait := p.start(0)
	if wait == nil {
		return false
	}
	p.busy, p.last = true, now
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		for {
			err := wait()
			p.mu.Lock()
			if err != nil {
				p.drop(i)
				i, wait = p.start(i + 1)
			}
			if err == nil || wait == nil {
				p.busy = false
				p.mu.Unlock()
				return
			}
			p.mu.Unlock()
		}
	}()
	return true
}

// start begins the chime with the first way from i on that can, dropping
// those that can't, under p.mu; nil wait if none can. The wait it returns
// ends its own timeout.
func (p *Player) start(i int) (int, func() error) {
	for ; i < len(p.ways); i++ {
		if p.bad[i] {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), Limit)
		wait, err := p.ways[i](ctx, WAV())
		if err != nil {
			cancel()
			p.drop(i)
			continue
		}
		return i, func() error { defer cancel(); return wait() }
	}
	return i, nil
}

// usable reports whether some way is left.
func (p *Player) usable() bool { return len(p.bad) < len(p.ways) }

func (p *Player) drop(i int) {
	if p.bad == nil {
		p.bad = map[int]bool{}
	}
	p.bad[i] = true
}

// Wait waits for the chime that plays now, if any, to end.
func (p *Player) Wait() {
	if p != nil {
		p.wg.Wait()
	}
}
