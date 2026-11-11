package message

import (
	"strings"
	"testing"
	"time"
)

func TestEncodeULID(t *testing.T) {
	var zero, max, ms1 [16]byte
	for i := range max {
		max[i] = 0xff
	}
	ms1[5] = 1 // one millisecond after the epoch, no randomness
	tests := []struct {
		in   [16]byte
		want string
	}{
		{zero, strings.Repeat("0", 26)},
		{max, "7" + strings.Repeat("Z", 25)},
		{ms1, "0000000001" + strings.Repeat("0", 16)},
	}
	for _, tt := range tests {
		if got := encodeULID(tt.in); got != tt.want {
			t.Errorf("encodeULID(%x) = %s, want %s", tt.in, got, tt.want)
		}
	}
}

func TestNewID(t *testing.T) {
	t1 := time.Date(2026, 11, 10, 14, 2, 11, 0, time.UTC)
	a, b, later := NewID(t1), NewID(t1), NewID(t1.Add(time.Millisecond))
	for _, id := range []string{a, b, later} {
		if !ValidID(id) {
			t.Fatalf("NewID returned %q, not a valid ULID", id)
		}
	}
	if a == b || a[:10] != b[:10] {
		t.Errorf("ids at the same millisecond: %s, %s; want the same time part and different random parts", a, b)
	}
	if later[:10] <= a[:10] {
		t.Errorf("a later id %s does not sort after %s", later, a)
	}
}

func TestValidID(t *testing.T) {
	tests := map[string]bool{
		"01JC9Z6V3K8R2ZQ4W7P5N1M0XA":  true,
		"7ZZZZZZZZZZZZZZZZZZZZZZZZZ":  true,
		"01jc9z6v3k8r2zq4w7p5n1m0xa":  false, // lower case
		"01JC9Z6V3K8R2ZQ4W7P5N1M0XU":  false, // U is not in the alphabet
		"01JC9Z6V3K8R2ZQ4W7P5N1M0XI":  false,
		"81JC9Z6V3K8R2ZQ4W7P5N1M0XA":  false, // over 128 bits
		"01JC9Z6V3K8R2ZQ4W7P5N1M0X":   false,
		"01JC9Z6V3K8R2ZQ4W7P5N1M0XAB": false,
		"":                            false,
	}
	for s, want := range tests {
		if got := ValidID(s); got != want {
			t.Errorf("ValidID(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestNewThreadID(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		id := NewThreadID()
		if !ValidThreadID(id) || seen[id] {
			t.Fatalf("NewThreadID returned %q (valid %v, seen before %v)", id, ValidThreadID(id), seen[id])
		}
		seen[id] = true
	}
}

func TestValidThreadID(t *testing.T) {
	tests := map[string]bool{
		"T-7f3k9q":  true,
		"T-000000":  true,
		"T-7f3k":    false, // too short
		"T-7f3k9q0": false,
		"T-7F3K9Q":  false, // upper case
		"T-7f3k9u":  false, // u is not in the alphabet
		"t-7f3k9q":  false,
		"7f3k9q":    false,
		"":          false,
	}
	for s, want := range tests {
		if got := ValidThreadID(s); got != want {
			t.Errorf("ValidThreadID(%q) = %v, want %v", s, got, want)
		}
	}
}
