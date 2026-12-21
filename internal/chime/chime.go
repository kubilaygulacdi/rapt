// Package chime is rapt's notification sound: three soft notes, a fifth up
// and a third back down (A5, E6, C♯6), about 0.8 s, made here as a WAV,
// and a Player that plays it through a way the system already has: at
// most one at a time, not again within a cooldown, and, when no way works,
// none, so the caller rings the terminal's bell instead.
package chime

import (
	"bytes"
	"encoding/binary"
	"math"
	"sync"
)

// Rate is the chime's sample rate: 16-bit mono PCM.
const Rate = 44100

// notes is the motif: each note's pitch (Hz), when it starts (s) and how
// loud it is beside the others.
var notes = [...]struct{ freq, at, gain float64 }{
	{880.00, 0.00, 0.85},  // A5
	{1318.51, 0.12, 0.75}, // E6
	{1108.73, 0.24, 1.00}, // C♯6
}

const (
	length = 0.80  // s, the whole chime
	ring   = 0.16  // s, how fast a note fades (its time constant)
	attack = 0.004 // s, how fast it starts, soft but no click
	fade   = 0.04  // s, the end ramps to silence
	peak   = 0.35  // of full scale: soft
)

var (
	wavOnce sync.Once
	wav     []byte
)

// WAV is the chime as a RIFF WAVE file. Callers must not change it.
func WAV() []byte {
	wavOnce.Do(func() { wav = encode(samples()) })
	return wav
}

// samples synthesizes the chime: each note a sine with a quieter octave
// and twelfth that fade faster, like a small bell or a marimba bar.
func samples() []int16 {
	n := int(length * Rate)
	f := make([]float64, n)
	top := 0.0
	for i := range f {
		t := float64(i) / Rate
		for _, x := range notes {
			d := t - x.at
			if d < 0 {
				continue
			}
			w := 2 * math.Pi * x.freq * d
			v := math.Sin(w) + 0.22*math.Sin(2*w)*math.Exp(-d/0.06) + 0.05*math.Sin(3*w)*math.Exp(-d/0.03)
			f[i] += x.gain * v * (1 - math.Exp(-d/attack)) * math.Exp(-d/ring)
		}
		if left := length - t; left < fade {
			f[i] *= left / fade
		}
		top = max(top, math.Abs(f[i]))
	}
	s := make([]int16, n)
	for i, v := range f {
		s[i] = int16(math.Round(v / top * peak * math.MaxInt16))
	}
	return s
}

// encode wraps s in a canonical 44-byte WAVE header.
func encode(s []int16) []byte {
	var b bytes.Buffer
	size := uint32(2 * len(s))
	w := func(v any) { _ = binary.Write(&b, binary.LittleEndian, v) }
	b.WriteString("RIFF")
	w(36 + size)
	b.WriteString("WAVEfmt ")
	w(uint32(16))       // fmt chunk size
	w(uint16(1))        // PCM
	w(uint16(1))        // mono
	w(uint32(Rate))     // sample rate
	w(uint32(2 * Rate)) // byte rate
	w(uint16(2))        // block align
	w(uint16(16))       // bits per sample
	b.WriteString("data")
	w(size)
	w(s)
	return b.Bytes()
}
