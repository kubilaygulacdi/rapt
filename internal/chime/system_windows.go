package chime

import (
	"context"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var playSound = windows.NewLazySystemDLL("winmm.dll").NewProc("PlaySoundW")

// PlaySound's flags: the sound is a WAV in memory, and no default sound
// plays in its place if it can't.
const (
	sndNoDefault = 0x0002
	sndMemory    = 0x0004
)

// System is Windows's own way to play the chime, PlaySound from winmm.dll
// in the system directory, from memory: nothing is written or installed.
// dir is not used. PlaySound plays to the end before it returns; it runs
// on a goroutine of its own, and a call still in it at ctx's end (a hung
// audio driver) is given up on, not stopped: wait reports ctx's error, so
// the Player drops this way and the bell rings from the next
// notification, and no other call into winmm is made. wav stays alive
// while that call holds it.
func System(dir string) []Way {
	return []Way{func(ctx context.Context, wav []byte) (func() error, error) {
		if err := playSound.Find(); err != nil {
			return nil, fmt.Errorf("find PlaySound: %w", err)
		}
		return func() error {
			return bounded(ctx, func() error {
				ok, _, err := playSound.Call(uintptr(unsafe.Pointer(&wav[0])), 0, sndMemory|sndNoDefault)
				runtime.KeepAlive(wav)
				if ok == 0 {
					return fmt.Errorf("PlaySound: %w", err)
				}
				return nil
			})
		}, nil
	}}
}
