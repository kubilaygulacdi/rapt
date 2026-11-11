package identity

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

const testHub = "0123456789abcdef"

// fixedID returns an identity whose key comes from a repeated seed byte, for
// known-answer tests.
func fixedID(handle string, seed byte) Identity {
	return Identity{Handle: handle, Name: handle, key: ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))}
}

func target(path string, p Purpose) Target { return Target{Hub: testHub, Path: path, Purpose: p} }

// Known answers, computed by a separate implementation of docs/design.md §4.1.
const (
	katPublicKey   = "ed25519:iojj3XQJ8ZX9UtstPLpdcspnCb8dlBIb83SIAbQPb1w="
	katFingerprint = "SHA256:1yerdYGl38rVrSvIKIX2boNcpF/nEicWmQzZdqy5mF0"
	katPayload     = "0000000b706f6b652d7369672d76310000001030313233343536373839616263646566" +
		"00000006617574686f72000000036164610000000f70656f706c652f6164612e6a736f6e" +
		"00000020ca3d163bab055381827226140568f3bef7eaac187cebd76878e0b63e9e442356"
	katAuthorSig = "poke-sig-v1\npurpose: author\nsigner: ada\n" +
		"key: SHA256:1yerdYGl38rVrSvIKIX2boNcpF/nEicWmQzZdqy5mF0\n" +
		"sig: PhF2Fpfm1pmduhLdpdKYh8ywGjpkS9ozYB+rvyClKY/rKbZZDHA4xvi8S2nvBYpUt7fYSN04RLWGL7Se8cP5Cg==\n"
	katCounterSig = "poke-sig-v1\npurpose: countersign\nsigner: bora\n" +
		"key: SHA256:2LrOlG8gXMZ0uDnPwr6l8FmUEfws6gfmF2qcGktJ/bM\n" +
		"sig: Y7q1mz0htS+yCEXHUkCDTKKs6fLjga/68T7WGIPiKPUKJK7LBCkT0n4mo/rQhl5N2AD5Vkl1qIh1dFji+nY6CQ==\n"
)

func TestKnownAnswers(t *testing.T) {
	ada, bora := fixedID("ada", 1), fixedID("bora", 2)
	content := []byte("{}\n")
	if got := ada.PublicKey().String(); got != katPublicKey {
		t.Errorf("public key %s, want %s", got, katPublicKey)
	}
	if got := ada.PublicKey().Fingerprint(); got != katFingerprint {
		t.Errorf("fingerprint %s, want %s", got, katFingerprint)
	}
	if got := hex.EncodeToString(payload(sigTag, target("people/ada.json", Author), "ada", content)); got != katPayload {
		t.Errorf("payload %s, want %s", got, katPayload)
	}
	if sig, err := ada.Sign(target("people/ada.json", Author), content); err != nil || string(sig) != katAuthorSig {
		t.Errorf("author Sign() = %q, %v; want %q", sig, err, katAuthorSig)
	}
	if sig, err := bora.Sign(target("people/ada.json", Countersign), content); err != nil || string(sig) != katCounterSig {
		t.Errorf("countersign Sign() = %q, %v; want %q", sig, err, katCounterSig)
	}
}

func TestSignVerify(t *testing.T) {
	ada, admin := fixedID("ada", 1), fixedID("bora", 2)
	const path = "people/ada.json"
	content := []byte(`{"handle":"ada"}` + "\n")
	sign := func(id Identity, p Purpose) []byte {
		sig, err := id.Sign(target(path, p), content)
		if err != nil {
			t.Fatal(err)
		}
		return sig
	}
	own, counter := sign(ada, Author), sign(admin, Countersign)
	adminOwn := sign(admin, Author) // e.g. the admin's signature on a file it wrote

	for _, tt := range []struct {
		name    string
		pub     PublicKey
		signer  string
		purpose Purpose
		sig     []byte
		ok      bool
	}{
		{"author sig", ada.PublicKey(), "ada", Author, own, true},
		{"countersig", admin.PublicKey(), "bora", Countersign, counter, true},
		{"author sig with countersigner key", admin.PublicKey(), "bora", Author, own, false},
		{"countersig with author key", ada.PublicKey(), "ada", Countersign, counter, false},
		{"author sig presented as countersig", admin.PublicKey(), "bora", Countersign, adminOwn, false},
		{"countersig presented as author sig", admin.PublicKey(), "bora", Author, counter, false},
		{"mismatched signer", ada.PublicKey(), "ada-old", Author, own, false},
	} {
		if err := Verify(tt.pub, tt.signer, target(path, tt.purpose), content, tt.sig); (err == nil) != tt.ok {
			t.Errorf("%s: Verify() error %v, want ok=%v", tt.name, err, tt.ok)
		}
	}
}

func TestVerifyTamper(t *testing.T) {
	id, other := fixedID("ada", 1), fixedID("bora", 2)
	pub := id.PublicKey()
	const path = "threads/2026/T-7f3k/001-request.v1.md"
	tg := target(path, Author)
	content := []byte("---\npoke: 1\n---\n# Refund webhook\n")
	good, err := id.Sign(tg, content)
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(pub, "ada", tg, content, good); err != nil {
		t.Fatalf("Verify(good) error: %v", err)
	}

	flipped := bytes.Clone(content)
	flipped[len(flipped)/2] ^= 0x01
	// resign builds a .sig over a hand-made payload, as an attacker could.
	resign := func(tag string, t Target, signer string) []byte {
		return Sig{t.Purpose, signer, pub.Fingerprint(), ed25519.Sign(id.key, payload(tag, t, signer, content))}.encode()
	}
	parsed, _ := ParseSig(good)
	badValue := bytes.Clone(parsed.Value)
	badValue[0] ^= 0x01
	replace := func(old, new string) []byte { return []byte(strings.Replace(string(good), old, new, 1)) }
	withPath := func(p string) Target { return target(p, Author) }

	tests := []struct {
		name    string
		pub     PublicKey
		signer  string
		t       Target
		content []byte
		sig     []byte
	}{
		{"one content byte changed", pub, "ada", tg, flipped, good},
		{"content truncated", pub, "ada", tg, content[:len(content)-1], good},
		{"content extended", pub, "ada", tg, append(bytes.Clone(content), '\n'), good},
		{"other path", pub, "ada", withPath("threads/2026/T-7f3k/002-answer.v1.md"), content, good},
		{"other thread", pub, "ada", withPath("threads/2026/T-0000/001-request.v1.md"), content, good},
		{"other hub", pub, "ada", Target{"fedcba9876543210", path, Author}, content, good},
		{"other purpose", pub, "ada", target(path, Countersign), content, good},
		{"non-canonical path", pub, "ada", withPath("threads/2026//T-7f3k/001-request.v1.md"), content, good},
		{"dot-dot path", pub, "ada", withPath("threads/../" + path), content, good},
		{"absolute path", pub, "ada", withPath("/" + path), content, good},
		{"other domain tag", pub, "ada", tg, content, resign("other-proto-v1", tg, "ada")},
		{"next version tag", pub, "ada", tg, content, resign("poke-sig-v2", tg, "ada")},
		{"tag line changed", pub, "ada", tg, content, replace("poke-sig-v1", "poke-sig-v2")},
		{"purpose line changed", pub, "ada", target(path, Countersign), content, replace("purpose: author", "purpose: countersign")},
		{"signer line changed", pub, "bora", tg, content, replace("signer: ada", "signer: bora")},
		{"signer not the expected one", pub, "ada-old", tg, content, good},
		{"key line names other key", pub, "ada", tg, content, replace(pub.Fingerprint(), other.PublicKey().Fingerprint())},
		{"signature bit flipped", pub, "ada", tg, content, Sig{Author, "ada", pub.Fingerprint(), badValue}.encode()},
		{"truncated sig", pub, "ada", tg, content, good[:len(good)-10]},
		{"missing final newline", pub, "ada", tg, content, good[:len(good)-1]},
		{"extra newline", pub, "ada", tg, content, append(bytes.Clone(good), '\n')},
		{"CRLF", pub, "ada", tg, content, bytes.ReplaceAll(good, []byte("\n"), []byte("\r\n"))},
		{"extra space", pub, "ada", tg, content, replace("sig: ", "sig:  ")},
		{"empty sig", pub, "ada", tg, content, nil},
		{"garbage sig", pub, "ada", tg, content, []byte("hello\x00\xff")},
		{"oversized sig", pub, "ada", tg, content, append(bytes.Clone(good), bytes.Repeat([]byte("x"), MaxSigSize)...)},
		{"wrong key", other.PublicKey(), "ada", tg, content, good},
		{"zero key", PublicKey{}, "ada", tg, content, good},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := Verify(tt.pub, tt.signer, tt.t, tt.content, tt.sig); err == nil {
				t.Error("Verify() succeeded, want an error")
			}
		})
	}
}

func TestSignRefuses(t *testing.T) {
	for name, tt := range map[string]struct {
		id Identity
		t  Target
	}{
		"no key":          {Identity{Handle: "ada"}, target("people/ada.json", Author)},
		"bad handle":      {fixedID("Ada", 1), target("people/ada.json", Author)},
		"bad hub id":      {fixedID("ada", 1), Target{"short", "people/ada.json", Author}},
		"no purpose":      {fixedID("ada", 1), target("people/ada.json", "")},
		"unknown purpose": {fixedID("ada", 1), target("people/ada.json", "approve")},
		"bad path":        {fixedID("ada", 1), target("people/", Author)},
	} {
		if sig, err := tt.id.Sign(tt.t, nil); err == nil {
			t.Errorf("%s: Sign() = %q, want an error", name, sig)
		}
	}
}

func TestSigPath(t *testing.T) {
	for _, tt := range []struct {
		path    string
		purpose Purpose
		signer  string
		want    string // "" means an error
	}{
		{"people/ada.json", Author, "ada", "people/ada.json.sig"},
		{"people/ada.json", Countersign, "bora", "people/ada.json.sig.d/bora.sig"},
		{"people/ada.json", Countersign, "sig", "people/ada.json.sig.d/sig.sig"},
		{"people/ada.json", Countersign, "../x", ""},
		{"people/ada.json", Countersign, "Bora", ""},
		{"people/ada.json", Countersign, "", ""},
		{"people/ada.json", "approve", "bora", ""},
		{"people/ada.json.sig", Author, "ada", ""},
		{"people/ada.json.sig.d/bora", Author, "ada", ""},
		{"../people/ada.json", Author, "ada", ""},
	} {
		got, err := SigPath(tt.path, tt.purpose, tt.signer)
		if got != tt.want || (err == nil) != (tt.want != "") {
			t.Errorf("SigPath(%q, %q, %q) = %q, %v; want %q", tt.path, tt.purpose, tt.signer, got, err, tt.want)
		}
	}
}

func TestCheckPath(t *testing.T) {
	for _, p := range []string{
		"hub.json", "people/ada.json", "projects/core-api.json", "threads/2026/T-7f3k/001-request.v1.md", "a/.b/c_d",
	} {
		if err := checkPath(p); err != nil {
			t.Errorf("checkPath(%q) = %v, want nil", p, err)
		}
	}
	for _, p := range []string{
		"", ".", "..", "/x", "x/", "a//b", "../x", "a/./b", "a/../b", "a b", "a\nb", "ä.md", `a\b`, "a:b", "a*b",
		"x.sig", "a.sig.d/b", "people/ada.json.sig.d/bora.sig", strings.Repeat("a", maxPathLen+1),
	} {
		if err := checkPath(p); err == nil {
			t.Errorf("checkPath(%q) = nil, want an error", p)
		}
	}
}

func TestValidHubID(t *testing.T) {
	for _, s := range []string{testHub, strings.Repeat("z", 64), "0000000000000000"} {
		if err := ValidHubID(s); err != nil {
			t.Errorf("ValidHubID(%q) = %v, want nil", s, err)
		}
	}
	for _, s := range []string{"", "0123456789abcde", strings.Repeat("a", 65), "0123456789ABCDEF", "0123456789abcde-", "0123456789abcdef\n"} {
		if err := ValidHubID(s); err == nil {
			t.Errorf("ValidHubID(%q) = nil, want an error", s)
		}
	}
}

func TestParsePublicKey(t *testing.T) {
	good := fixedID("ada", 1).PublicKey().String()
	if k, err := ParsePublicKey(good); err != nil || k.String() != good {
		t.Fatalf("ParsePublicKey(%q) = %v, %v", good, k, err)
	}
	b64 := strings.TrimPrefix(good, "ed25519:")
	short := base64.StdEncoding.EncodeToString(make([]byte, 31))
	for _, s := range []string{
		"", "ed25519:", b64, "ED25519:" + b64, "ed25519: " + b64, "ed25519:" + b64 + " ",
		"ed25519:" + strings.TrimSuffix(b64, "="), // no padding
		"ed25519:" + b64[:20] + "\n" + b64[20:],   // the decoder skips newlines
		"ed25519:" + b64[:42] + "x=",              // non-zero padding bits
		"ed25519:" + short, "ed25519:" + b64 + "AAAA",
	} {
		if k, err := ParsePublicKey(s); err == nil {
			t.Errorf("ParsePublicKey(%q) = %v, want an error", s, k)
		}
	}
}

// Every blocklisted encoding, with either sign bit, is refused by
// ParsePublicKey and Verify, and really is weak: crypto/ed25519 accepts
// R = identity, S = 0 from it for some message within a few tries (for any
// message, at order 1). That checks the blocklist's constants.
func TestSmallOrderKeys(t *testing.T) {
	reviewers, err := base64.StdEncoding.DecodeString("AQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(reviewers) != smallOrder[1] {
		t.Fatalf("the reviewer's key is not the identity encoding")
	}
	forged := append([]byte{1}, make([]byte, 63)...) // R = identity, S = 0
	for _, h := range smallOrder {
		for _, sign := range []byte{0, 0x80} {
			var k PublicKey
			hex.Decode(k[:], []byte(h))
			k[31] |= sign
			if _, err := ParsePublicKey(k.String()); err == nil {
				t.Errorf("ParsePublicKey(%s) accepted a small-order key", k)
			}
			if err := Verify(k, "ada", target("people/ada.json", Author), nil, nil); err == nil || !strings.Contains(err.Error(), "small-order") {
				t.Errorf("Verify with %s: error %v, want a small-order refusal", k, err)
			}
			weak := false
			for i := 0; i < 256 && !weak; i++ {
				weak = ed25519.Verify(k[:], []byte(fmt.Sprint("message ", i)), forged)
			}
			if !weak {
				t.Errorf("%s is blocklisted but no forgery verified; is the constant right?", k)
			}
		}
	}
	// A real key is not on the list.
	if hasSmallOrder(fixedID("ada", 1).PublicKey()) {
		t.Error("a generated key counts as small-order")
	}
}

func TestParseSigOversized(t *testing.T) {
	// 16 MiB of newlines: splitting it first would allocate ~256 MiB.
	big := bytes.Repeat([]byte("\n"), 16<<20)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, err := ParseSig(big)
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("ParseSig accepted a 16 MiB .sig")
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 1<<20 {
		t.Errorf("ParseSig allocated %d bytes for an oversized .sig, want < 1 MiB", n)
	}
	if _, err := ParseSig(bytes.Repeat([]byte("x"), MaxSigSize+1)); err == nil {
		t.Error("ParseSig accepted MaxSigSize+1 bytes")
	}
}

func FuzzParseSig(f *testing.F) {
	f.Add([]byte(katAuthorSig))
	f.Add([]byte(katCounterSig))
	f.Add([]byte(""))
	f.Add([]byte("poke-sig-v1\npurpose: \nsigner: \nkey: \nsig: \n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		s, err := ParseSig(b)
		if err != nil {
			return
		}
		// Only one encoding is accepted: what parses re-encodes to itself.
		if got := s.encode(); !bytes.Equal(got, b) {
			t.Errorf("ParseSig accepted non-canonical %q (canonical %q)", b, got)
		}
	})
}

func FuzzParsePublicKey(f *testing.F) {
	f.Add(katPublicKey)
	f.Add("ed25519:")
	f.Add("ed25519:AAAA\nAAAA")
	f.Fuzz(func(t *testing.T, s string) {
		k, err := ParsePublicKey(s)
		if err == nil && (k.String() != s || hasSmallOrder(k)) {
			t.Errorf("ParsePublicKey accepted %q (canonical %q)", s, k)
		}
	})
}

// FuzzVerify checks that Verify never panics and accepts nothing but the one
// signed (hub, path, purpose, signer, content, .sig).
func FuzzVerify(f *testing.F) {
	id := fixedID("ada", 1)
	tg := target("people/ada.json", Author)
	content := []byte("{}\n")
	good, _ := id.Sign(tg, content)
	f.Add(tg.Hub, tg.Path, string(tg.Purpose), "ada", content, good)
	f.Add("", "", "", "", []byte(nil), []byte(nil))
	f.Fuzz(func(t *testing.T, hub, path, purpose, signer string, c, sig []byte) {
		got := Target{hub, path, Purpose(purpose)}
		if Verify(id.PublicKey(), signer, got, c, sig) == nil &&
			(got != tg || signer != "ada" || !bytes.Equal(c, content) || !bytes.Equal(sig, good)) {
			t.Errorf("Verify accepted %+v, signer %q, content %q, sig %q", got, signer, c, sig)
		}
	})
}

// FuzzSigPath checks that signature locations are never signable paths and
// that two different (path, purpose, signer) never share one.
func FuzzSigPath(f *testing.F) {
	f.Add("people/ada.json", false, "ada", "people/ada.json.sig.d/bora", true, "ada")
	f.Add("a", true, "sig", "a.sig.d/sig", false, "bo")
	f.Fuzz(func(t *testing.T, p1 string, c1 bool, h1, p2 string, c2 bool, h2 string) {
		purpose := func(c bool) Purpose {
			if c {
				return Countersign
			}
			return Author
		}
		s1, err1 := SigPath(p1, purpose(c1), h1)
		s2, err2 := SigPath(p2, purpose(c2), h2)
		if err1 == nil && checkPath(s1) == nil {
			t.Errorf("SigPath(%q) = %q, a signable path", p1, s1)
		}
		same := p1 == p2 && c1 == c2 && (!c1 || h1 == h2)
		if err1 == nil && err2 == nil && s1 == s2 && !same {
			t.Errorf("SigPath(%q, %v, %q) == SigPath(%q, %v, %q) == %q", p1, c1, h1, p2, c2, h2, s1)
		}
	})
}
