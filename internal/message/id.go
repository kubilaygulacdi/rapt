package message

import (
	"crypto/rand"
	"encoding/binary"
	"strings"
	"time"
)

// crockford is Crockford's base32 alphabet, used by ULIDs.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// threadAlphabet is the same alphabet in lower case, for thread ids.
const threadAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"

// threadIDLen is the number of random characters in a thread id.
const threadIDLen = 6

// NewID returns a new message id: a ULID, that is the 48-bit Unix time of t
// in milliseconds and 80 random bits, as 26 Crockford base32 characters. Ids
// sort by time.
func NewID(t time.Time) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], uint64(t.UnixMilli())<<16)
	rand.Read(b[6:]) // never fails since Go 1.24
	return encodeULID(b)
}

// encodeULID writes 128 bits as 26 base32 characters, five bits each, so the
// first character carries only the top three bits.
func encodeULID(b [16]byte) string {
	hi, lo := binary.BigEndian.Uint64(b[:8]), binary.BigEndian.Uint64(b[8:])
	var out [26]byte
	for i := len(out) - 1; i >= 0; i-- {
		out[i] = crockford[lo&31]
		lo = lo>>5 | hi<<59
		hi >>= 5
	}
	return string(out[:])
}

// ValidID reports whether s is a ULID in canonical (upper-case) form.
func ValidID(s string) bool {
	return len(s) == 26 && s[0] <= '7' && inAlphabet(s, crockford)
}

// NewThreadID returns a new thread id: "T-" and six random lower-case base32
// characters, such as T-7f3k9q. That is 30 bits: two ids collide by chance
// with probability about n²/2³¹ among n threads (under 0.5% at 3,000).
// Whoever starts a thread should still check the hub for a clash.
func NewThreadID() string {
	var b [threadIDLen]byte
	rand.Read(b[:])
	id := []byte("T-")
	for _, c := range b {
		id = append(id, threadAlphabet[c&31])
	}
	return string(id)
}

// ValidThreadID reports whether s is a thread id as NewThreadID makes them.
func ValidThreadID(s string) bool {
	rest, ok := strings.CutPrefix(s, "T-")
	return ok && len(rest) == threadIDLen && inAlphabet(rest, threadAlphabet)
}

func inAlphabet(s, alphabet string) bool {
	for i := range len(s) {
		if strings.IndexByte(alphabet, s[i]) < 0 {
			return false
		}
	}
	return true
}
