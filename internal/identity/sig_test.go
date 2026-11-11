package identity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
)

// fixedID returns an identity whose key comes from a repeated seed byte, for
// known-answer tests.
func fixedID(handle string, seed byte) Identity {
	return Identity{Handle: handle, Name: handle, key: ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))}
}

// Known answers, computed by a separate implementation of docs/design.md §4.1.
const (
	katPublicKey   = "ed25519:iojj3XQJ8ZX9UtstPLpdcspnCb8dlBIb83SIAbQPb1w="
	katFingerprint = "SHA256:1yerdYGl38rVrSvIKIX2boNcpF/nEicWmQzZdqy5mF0"
	katSig         = "poke-sig-v1\n" +
		"signer: ada\n" +
		"key: SHA256:1yerdYGl38rVrSvIKIX2boNcpF/nEicWmQzZdqy5mF0\n" +
		"sig: Jk5MHNnGIgmi5/1MPKtom8e3EH32mgBaadQZdBPgjxCogeuNfFCww/RrJUgFfGboOgViVWhYbSOpOn+MqoTJBw==\n"
)

func TestKnownAnswers(t *testing.T) {
	id := fixedID("ada", 1)
	if got := id.PublicKey().String(); got != katPublicKey {
		t.Errorf("public key %s, want %s", got, katPublicKey)
	}
	if got := id.PublicKey().Fingerprint(); got != katFingerprint {
		t.Errorf("fingerprint %s, want %s", got, katFingerprint)
	}
	sum := sha256.Sum256([]byte("{}\n"))
	wantPayload := "\x00\x00\x00\x0bpoke-sig-v1" + "\x00\x00\x00\x03ada" + "\x00\x00\x00\x0fpeople/ada.json" + "\x00\x00\x00\x20" + string(sum[:])
	if got := payload(sigTag, "ada", "people/ada.json", []byte("{}\n")); string(got) != wantPayload {
		t.Errorf("payload %x, want %x", got, wantPayload)
	}
	sig, err := id.Sign("people/ada.json", []byte("{}\n"))
	if err != nil || string(sig) != katSig {
		t.Errorf("Sign() = %q, %v; want %q", sig, err, katSig)
	}
}

func TestSignVerify(t *testing.T) {
	ada, bora := fixedID("ada", 1), fixedID("bora", 2)
	const path = "people/ada.json"
	content := []byte(`{"handle":"ada"}` + "\n")

	own, err := ada.Sign(path, content)
	if err != nil {
		t.Fatal(err)
	}
	// A countersignature is the same path and content signed by a second key,
	// stored at CountersigPath.
	counter, err := bora.Sign(path, content)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		pub  PublicKey
		sig  []byte
		ok   bool
	}{
		{"own with own key", ada.PublicKey(), own, true},
		{"countersig with countersigner key", bora.PublicKey(), counter, true},
		{"own with countersigner key", bora.PublicKey(), own, false},
		{"countersig with own key", ada.PublicKey(), counter, false},
	} {
		if err := Verify(tt.pub, path, content, tt.sig); (err == nil) != tt.ok {
			t.Errorf("%s: Verify() error %v, want ok=%v", tt.name, err, tt.ok)
		}
	}
	if got, want := CountersigPath(path, "bora"), "people/ada.json.bora.sig"; got != want {
		t.Errorf("CountersigPath() = %q, want %q", got, want)
	}
	if got, want := SigPath(path), "people/ada.json.sig"; got != want {
		t.Errorf("SigPath() = %q, want %q", got, want)
	}
}

func TestVerifyTamper(t *testing.T) {
	id, other := fixedID("ada", 1), fixedID("bora", 2)
	pub := id.PublicKey()
	const path = "threads/2026/T-7f3k/001-request.v1.md"
	content := []byte("---\npoke: 1\n---\n# Refund webhook\n")
	good, err := id.Sign(path, content)
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(pub, path, content, good); err != nil {
		t.Fatalf("Verify(good) error: %v", err)
	}

	flipped := bytes.Clone(content)
	flipped[len(flipped)/2] ^= 0x01
	// resign builds a .sig over a hand-made payload, as an attacker could.
	resign := func(tag, signer, p string) []byte {
		return Sig{signer, pub.Fingerprint(), ed25519.Sign(id.key, payload(tag, signer, p, content))}.encode()
	}
	parsed, _ := ParseSig(good)
	badValue := bytes.Clone(parsed.Value)
	badValue[0] ^= 0x01
	replace := func(old, new string) []byte { return []byte(strings.Replace(string(good), old, new, 1)) }

	tests := []struct {
		name    string
		pub     PublicKey
		path    string
		content []byte
		sig     []byte
	}{
		{"one content byte changed", pub, path, flipped, good},
		{"content truncated", pub, path, content[:len(content)-1], good},
		{"content extended", pub, path, append(bytes.Clone(content), '\n'), good},
		{"other path", pub, "threads/2026/T-7f3k/002-answer.v1.md", content, good},
		{"other thread", pub, "threads/2026/T-0000/001-request.v1.md", content, good},
		{"non-canonical path", pub, "threads/2026//T-7f3k/001-request.v1.md", content, good},
		{"dot-dot path", pub, "threads/../" + path, content, good},
		{"absolute path", pub, "/" + path, content, good},
		{"other domain tag", pub, path, content, resign("other-proto-v1", "ada", path)},
		{"next version tag", pub, path, content, resign("poke-sig-v2", "ada", path)},
		{"tag line changed", pub, path, content, replace("poke-sig-v1", "poke-sig-v2")},
		{"signer line changed", pub, path, content, replace("signer: ada", "signer: bora")},
		{"key line names other key", pub, path, content, replace(pub.Fingerprint(), other.PublicKey().Fingerprint())},
		{"signature bit flipped", pub, path, content, Sig{"ada", pub.Fingerprint(), badValue}.encode()},
		{"truncated sig", pub, path, content, good[:len(good)-10]},
		{"missing final newline", pub, path, content, good[:len(good)-1]},
		{"extra newline", pub, path, content, append(bytes.Clone(good), '\n')},
		{"CRLF", pub, path, content, bytes.ReplaceAll(good, []byte("\n"), []byte("\r\n"))},
		{"extra space", pub, path, content, replace("sig: ", "sig:  ")},
		{"empty sig", pub, path, content, nil},
		{"garbage sig", pub, path, content, []byte("hello\x00\xff")},
		{"oversized sig", pub, path, content, append(bytes.Clone(good), bytes.Repeat([]byte("x"), maxSigFileSize)...)},
		{"wrong key", other.PublicKey(), path, content, good},
		{"zero key", PublicKey{}, path, content, good},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := Verify(tt.pub, tt.path, tt.content, tt.sig); err == nil {
				t.Error("Verify() succeeded, want an error")
			}
		})
	}
}

func TestSignRefuses(t *testing.T) {
	for name, tt := range map[string]struct {
		id   Identity
		path string
	}{
		"no key":        {Identity{Handle: "ada"}, "people/ada.json"},
		"bad handle":    {fixedID("Ada", 1), "people/ada.json"},
		"empty path":    {fixedID("ada", 1), ""},
		"dot path":      {fixedID("ada", 1), "."},
		"trailing /":    {fixedID("ada", 1), "people/"},
		"too long path": {fixedID("ada", 1), strings.Repeat("a", maxPathLen+1)},
	} {
		if sig, err := tt.id.Sign(tt.path, nil); err == nil {
			t.Errorf("%s: Sign() = %q, want an error", name, sig)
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
		"ed25519:" + base64.StdEncoding.EncodeToString(make([]byte, 32)), // all zero
	} {
		if k, err := ParsePublicKey(s); err == nil {
			t.Errorf("ParsePublicKey(%q) = %v, want an error", s, k)
		}
	}
}

func FuzzParseSig(f *testing.F) {
	good, _ := fixedID("ada", 1).Sign("people/ada.json", []byte("{}\n"))
	f.Add(good)
	f.Add([]byte(""))
	f.Add([]byte("poke-sig-v1\nsigner: \nkey: \nsig: \n"))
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
		if err == nil && k.String() != s {
			t.Errorf("ParsePublicKey accepted non-canonical %q (canonical %q)", s, k)
		}
	})
}

// FuzzVerify checks that Verify never panics and accepts nothing but the one
// signed (path, content, .sig) triple.
func FuzzVerify(f *testing.F) {
	id := fixedID("ada", 1)
	const path = "people/ada.json"
	content := []byte("{}\n")
	good, _ := id.Sign(path, content)
	f.Add(path, content, good)
	f.Add("", []byte(nil), []byte(nil))
	f.Fuzz(func(t *testing.T, p string, c, sig []byte) {
		if Verify(id.PublicKey(), p, c, sig) == nil && (p != path || !bytes.Equal(c, content) || !bytes.Equal(sig, good)) {
			t.Errorf("Verify accepted path %q, content %q, sig %q", p, c, sig)
		}
	})
}
