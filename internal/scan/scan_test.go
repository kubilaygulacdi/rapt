package scan

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/big"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// Fixtures are built from parts at run time, so no real-looking token sits
// in the repository. They are obviously fake but still match.
var rep = strings.Repeat

func b64url(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

// withLuhn appends the Luhn check digit to d (computed here, not with card).
func withLuhn(d string) string {
	sum := 0
	for i := range len(d) {
		x := int(d[len(d)-1-i] - '0')
		if i%2 == 0 {
			if x *= 2; x > 9 {
				x -= 9
			}
		}
		sum += x
	}
	return d + strconv.Itoa((10-sum%10)%10)
}

// makeIBAN returns country + check digits + bban, grouped by four.
func makeIBAN(country, bban string) string {
	var num strings.Builder
	for _, c := range bban + country + "00" {
		if c >= 'A' {
			num.WriteString(strconv.Itoa(int(c-'A') + 10))
		} else {
			num.WriteRune(c)
		}
	}
	n, _ := new(big.Int).SetString(num.String(), 10)
	check := 98 - new(big.Int).Mod(n, big.NewInt(97)).Int64()
	return group4(fmt.Sprintf("%s%02d%s", country, check, bban))
}

func makeTCKN(nine string) string {
	d := make([]int, 9)
	for i := range d {
		d[i] = int(nine[i] - '0')
	}
	odd, even := d[0]+d[2]+d[4]+d[6]+d[8], d[1]+d[3]+d[5]+d[7]
	d10 := ((odd*7-even)%10 + 10) % 10
	return nine + strconv.Itoa(d10) + strconv.Itoa((odd+even+d10)%10)
}

func group4(s string) string {
	var parts []string
	for len(s) > 4 {
		parts, s = append(parts, s[:4]), s[4:]
	}
	return strings.Join(append(parts, s), " ")
}

// lastDigit changes the last digit of s, which breaks any check digit.
func lastDigit(s string) string {
	return s[:len(s)-1] + strconv.Itoa((int(s[len(s)-1]-'0')+1)%10)
}

func ruleIDs(flags []Flag) []string {
	var ids []string
	for _, f := range flags {
		ids = append(ids, f.Rule)
	}
	return ids
}

type ruleCase struct{ rule, hit, miss string }

// ruleCases pairs, for every rule, a text that must raise exactly that flag
// with a near miss that must raise none.
func ruleCases() []ruleCase {
	serviceAccount := func(typ, field string) string {
		return "{\n  \"type\": \"" + typ + "\",\n  \"project_id\": \"demo\",\n  " + field + "\n}"
	}
	digest := sha256.Sum256([]byte("rapt scanner fixture"))
	awsKeyID := "AKIA" + "QZ7X" + rep("A1B2", 3)
	iban := makeIBAN("DE", "100100100100100100")
	cardNo := withLuhn("400012345678901")
	return []ruleCase{
		{"gcp-service-account",
			serviceAccount("service_account", `"private_key": "-----BEGIN PRIVATE KEY-----\n`+rep("MIIEv", 10)+`\n-----END PRIVATE KEY-----\n",`),
			serviceAccount("service_account", `"private_key_id": "`+rep("0f", 20)+`",`)},
		{"private-key",
			"-----BEGIN OPENSSH " + "PRIVATE KEY-----\n" + rep("QUJD", 16) + "\n-----END OPENSSH PRIVATE KEY-----",
			"-----BEGIN PUBLIC KEY----- is fine to share; the private key is not\n" + rep("MIIB", 16) + "\n-----END PUBLIC KEY-----"},
		{"aws-access-key", "aws_access_key_id = " + awsKeyID, "aws_access_key_id = " + awsKeyID[:19]},
		{"aws-secret-key", "aws_secret_access_key = " + rep("wJa9/Kq+Zx", 4),
			"aws_secret_access_key = " + "wJalrXUtnFEMI/K7MDENG/bPxRfiCY" + "EXAMPLEKEY"},
		{"azure-storage-key",
			"DefaultEndpointsProtocol=https;AccountName=demo;AccountKey=" + rep("Ab3+", 22) + "==;EndpointSuffix=core.windows.net",
			"DefaultEndpointsProtocol=https;AccountName=demo;AccountKey=<key>;EndpointSuffix=core.windows.net"},
		{"github-token", "GITHUB_TOKEN=" + "gh" + "p_" + rep("a1", 18), "the old gh" + "p_" + rep("a1", 17) + " was rotated"},
		{"github-token", "github" + "_pat_" + rep("11AB", 5) + "_" + rep("cd34", 15), "see github_pat_" + "docs"},
		{"gitlab-token", "use gl" + "pat-" + rep("x9Y8", 5), "use glpat-" + "x9Y8"},
		{"slack-webhook", "post to https://hooks.slack" + ".com/services/T0000/B0000/" + rep("XyZ1", 6),
			"post to https://hooks.slack.com/services/"},
		{"slack-token", "bot: " + "xo" + "xb-" + "1234567890-" + rep("aB3", 8), "bot: xoxb-" + "1234"},
		{"stripe-key", "live key " + "sk" + "_live_" + rep("4eC3", 6), "test key sk_test_" + rep("4eC3", 6)},
		{"azure-sas", "https://acct.blob.core.windows.net/x.csv?sv=2022-11-02&sp=r&sig=" + url.QueryEscape(base64.StdEncoding.EncodeToString(digest[:])),
			"https://acct.blob.core.windows.net/x.csv?sv=2022-11-02&sp=r&sig=" + rep("abcd", 6)},
		{"gcp-api-key", "key=" + "AI" + "za" + "Sy" + rep("A1b2C3d4e5", 3) + "xyz", "the AIza" + "Sy prefix"},
		{"digitalocean-token", "do" + "p_v1_" + rep("a1b2c3d4", 8), "do" + "p_v1_" + rep("a1b2c3d4", 7)},
		{"shopify-token", "shp" + "at_" + rep("0a1b", 8), "shp" + "at_" + rep("0a1b", 7)},
		{"age-secret-key", "AGE-SECRET-" + "KEY-1" + rep("QPZRY9X8", 7) + "GF", "AGE-SECRET-KEY-1" + "QPZRY9X8"},
		{"anthropic-key", "sk-" + "ant-" + "api03-" + rep("Zx9Q", 10), "sk-ant-" + "short"},
		{"openai-key", "sk-" + "proj-" + rep("Ab1Cd2", 8), "sk-" + "this-is-a-long-kebab-case-name-not-a-key"},
		{"jwt", "Authorization: Bearer " + b64url(`{"alg":"HS256","typ":"JWT"}`) + "." + b64url(`{"sub":"demo"}`) + "." + rep("sig0", 6),
			"Bearer " + b64url(`{"typ":"JWT"}`) + "." + b64url(`{"sub":"demo"}`) + "." + rep("sig0", 6)},
		{"url-password", "DATABASE_URL=postgres://app:" + "S3cr3t-Pa55" + "@db.internal.net:5432/app",
			"DATABASE_URL=postgres://app:password@db.internal.net:5432/app"},
		{"auth-header", "Authorization: Bearer " + "a3f9c0e18b7d" + rep("4f2a", 5), "Authorization: Bearer ${CORE_API_TOKEN}"},
		{"auth-header", "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("ada:"+"Tr0ub4dor")), "Authorization: Bearer YOUR_ACCESS_TOKEN"},
		{"secret-assignment", `DB_PASSWORD="Tr0ub4dor` + `&3x"`, `DB_PASSWORD="${DB_PASSWORD}"`},
		{"secret-assignment", "client_secret: " + "k3y-" + "9fQ2", `password := os.Getenv("DB_PASSWORD")`},
		{"secret-assignment", `"api_key": "` + "a1b2c3d4" + "e5f6" + `"`, `"api_key": "test-api-key-for-unit-tests"`},
		{"secret-assignment", "password: hunter" + "22", "password_file: /run/secrets/db-password-2"},
		{"secret-assignment", serviceAccount("authorized_user", `"private_key": "`+rep("MIIEv", 10)+`"`), `"private_key": "<redacted>"`},
		{"high-entropy", "blob: " + base64.RawStdEncoding.EncodeToString(digest[:]), "blob: " + hex.EncodeToString(digest[:])},
		{"encoded-text", "detail: " + base64.StdEncoding.EncodeToString([]byte("db.password=hunter22 and more")), "detail: " + base64.StdEncoding.EncodeToString([]byte("pw=hunter22"))},
		{"encoded-text", "detail: " + hex.EncodeToString([]byte("db.password=hunter22")), "commit " + hex.EncodeToString(digest[:20])},
		{"secret-assignment", "DB_PASSWORD=Pa(ss)w0rd!x9", "\t\tPassword: cfg.Password,"},
		{"secret-assignment", "password: CorrectHorseBattery", "token: refreshed every hour."},
		{"secret-assignment", "db.password=?xK9/pq2Lm", "password: *db_password"},
		{"secret-assignment", "PASSWORD=ab;cd1234XYZ", "password: str = get_password()"},
		{"secret-assignment", "  spring.datasource.password = s3cr3t,Pw0rd # prod", "export PGPASSWORD=$DB_PASSWORD # from the vault"},
		{"secret-assignment", "docker login -p Pa(ss)w0rd!x9 registry.example.com", "docker login -p $(cat pw.txt) registry.example.com"},
		{"high-entropy", "client secret " + "pi_" + "3QbJ4hLkdIwHu7ix28a3tqPa" + "_secret_" + "Xk9Rw2Lp7Vn4Qz8Ty6Mb", "payment " + "pi_" + "3QbJ4hLkdIwHu7ix28a3tqPa"},
		{"email", "ping bora" + "@" + "checkout-web.dev", "ping bora@checkout-web.example"},
		{"phone", "call +90 532 " + "123 45 67", "call +90 532 123"},
		{"phone", "call (415) 555-" + "0132", "call 415-555"},
		{"phone", "tel 0212 555 " + "01 32", "build 2026-11-13 0212"},
		{"phone", `"phone": "0532` + `1234567"`, "order 01234567890 shipped"},
		{"phone", "tel: 0212" + "5550132", "invoice 02125550132 paid"},
		{"iban", "IBAN " + iban, "IBAN " + lastDigit(iban)},
		{"card", "card " + group4(cardNo), "card " + group4(lastDigit(cardNo))},
		{"card", "card " + cardNo, "id 1" + cardNo[1:]},
		{"us-ssn", "SSN 234-56-" + "7891", "SSN 666-56-7891"},
		{"tr-tckn", "TCKN " + makeTCKN("384756192"), "TCKN " + lastDigit(makeTCKN("384756192"))},
		{"ipv4", "egress 81.2.69." + "160", "egress 203.0.113.160"},
	}
}

func TestRules(t *testing.T) {
	covered := map[string]bool{}
	for _, c := range ruleCases() {
		covered[c.rule] = true
		if got := ruleIDs(Scan(c.hit)); !slices.Equal(got, []string{c.rule}) {
			t.Errorf("Scan(%q) rules = %v, want [%s]", c.hit, got, c.rule)
		}
		if got := Scan(c.miss); len(got) > 0 {
			t.Errorf("near miss for %s: Scan(%q) = %+v, want no flags", c.rule, c.miss, got)
		}
	}
	for _, r := range rules {
		if !covered[r.id] {
			t.Errorf("rule %s has no test case", r.id)
		}
	}
}

func TestAllowances(t *testing.T) {
	for _, text := range []string{
		"AKIAIOSFODNN7EXAMPLE",
		"gh" + "p_" + rep("x", 36),
		"sk" + "_live_" + rep("0", 24),
		"ada@example.com, ops@api.example.org, bora@mail.example.net, root@mail.example, qa@ci.test",
		"git@github.com:acme/core-api.git",
		"192.0.2.10 198.51.100.7 203.0.113.250 10.1.2.3 172.16.0.5 192.168.1.1 127.0.0.1 169.254.1.1 100.64.0.1 0.0.0.0 224.0.0.251",
		"4242 4242 4242 4242 and 4111111111111111",
		"SSN 123-45-6789",
		"password: ${DB_PASSWORD}",
		`token = "<your-token>"`,
		`api_key: "your_api_key_here"`,
		`secret: "{{ .Values.secret }}"`,
		"redis://:changeme@cache.internal:6379",
		"version 1.2.3.4.5",
		"pubkey ed25519:" + base64.StdEncoding.EncodeToString([]byte(rep("k3Y!", 8))),
	} {
		if got := Scan(text); len(got) > 0 {
			t.Errorf("Scan(%q) = %+v, want no flags", text, got)
		}
	}
}

func TestPosition(t *testing.T) {
	text := "first line\r\n\nnaïve → bora@checkout-web.dev and " + "AKIA" + "QZ7X" + rep("A1B2", 3) + "\n"
	want := []Flag{
		{Line: 3, Col: 9, Kind: PII, Rule: "email", Excerpt: "bora…(21)"},
		{Line: 3, Col: 35, Kind: Secret, Rule: "aws-access-key", Excerpt: "AKIA…(20)"},
	}
	if got := Scan(text); !slices.Equal(got, want) {
		t.Errorf("Scan = %+v\nwant   %+v", got, want)
	}
}

// TestFlagsNeverHoldTheValue checks every flag the rule cases raise: the
// excerpt keeps at most 4 leading characters of the value, and no field
// holds the value itself.
func TestFlagsNeverHoldTheValue(t *testing.T) {
	for _, c := range ruleCases() {
		for _, f := range Scan(c.hit) {
			line := []rune(strings.Split(c.hit, "\n")[f.Line-1])
			prefix, rest, ok := strings.Cut(f.Excerpt, "…(")
			n, err := strconv.Atoi(strings.TrimSuffix(rest, ")"))
			if !ok || err != nil || !strings.HasSuffix(rest, ")") || f.Col-1+n > len(line) {
				t.Errorf("%s: malformed excerpt or position %+v", c.rule, f)
				continue
			}
			v := string(line[f.Col-1 : f.Col-1+n])
			if utf8.RuneCountInString(prefix) > 4 || !strings.HasPrefix(v, prefix) {
				t.Errorf("%s: excerpt %q keeps more than 4 leading characters of the value", c.rule, f.Excerpt)
			}
			if s := fmt.Sprintf("%#v", f); strings.Contains(s, v) {
				t.Errorf("%s: flag %s holds the value", c.rule, s)
			}
		}
	}
	if got := mask("ab"); got != "…(2)" {
		t.Errorf("mask(ab) = %q, want …(2)", got)
	}
}

// TestHighEntropyTuning shows the threshold on random data: random keys are
// flagged, while SHAs, ULIDs, UUIDs and camelCase names never are, and
// base64 of words only as encoded text.
func TestHighEntropyTuning(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	random := func(alphabet string, n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[r.IntN(len(alphabet))]
		}
		return string(b)
	}
	const base62 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	hits, total := 0, 2000
	for i := range total {
		alphabet := base62
		if i%2 == 1 {
			alphabet += "+/"
		}
		if slices.Contains(ruleIDs(Scan("v "+random(alphabet, 22+i%43))), "high-entropy") {
			hits++
		}
	}
	if hits < total*99/100 {
		t.Errorf("random keys flagged: %d of %d, want at least 99%%", hits, total)
	}
	words := strings.Fields("refund webhook order amount currency retry status checkout core api event signature handler queue")
	for range 500 {
		b := make([]byte, 20)
		for i := range b {
			b[i] = byte(r.UintN(256))
		}
		var sentence, camel []string
		for range 2 + r.IntN(10) {
			w := words[r.IntN(len(words))]
			sentence, camel = append(sentence, w), append(camel, strings.ToUpper(w[:1])+w[1:])
		}
		for _, s := range []string{
			hex.EncodeToString(b),                                                   // a commit SHA
			strings.ToUpper(hex.EncodeToString(b)),                                  // upper-case hex
			random("0123456789ABCDEFGHJKMNPQRSTVWXYZ", 26),                          // a ULID
			fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:16]), // a UUID
			strings.Join(camel, "") + strconv.Itoa(r.IntN(100)),                     // a long Go or TS name
		} {
			if got := Scan("v " + s); len(got) > 0 {
				t.Errorf("Scan(%q) = %+v, want no flags", s, got)
			}
		}
		// Base64 of words is not a random key, but text hidden in an
		// encoding: flagged as that once long enough to carry a secret.
		enc := base64.StdEncoding.EncodeToString([]byte(strings.Join(sentence, " ")))
		want := []string(nil)
		if len(strings.TrimRight(enc, "=")) >= 24 {
			want = []string{"encoded-text"}
		}
		if got := ruleIDs(Scan("v " + enc)); !slices.Equal(got, want) {
			t.Errorf("Scan(%q) = %v, want %v", enc, got, want)
		}
	}
}

func TestFalsePositiveCorpus(t *testing.T) {
	files, err := filepath.Glob("testdata/fp/*")
	if err != nil || len(files) < 6 {
		t.Fatalf("corpus: %v files, %v", len(files), err)
	}
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range Scan(string(b)) {
			if f.Rule == "encoded-text" && encodedFixtures[filepath.Base(name)+":"+strconv.Itoa(f.Line)] {
				continue
			}
			t.Errorf("%s:%d:%d: %s %s %s", name, f.Line, f.Col, f.Kind, f.Rule, f.Excerpt)
		}
	}
}

// encodedFixtures are the corpus lines that hold base64 of text, which is
// flagged on purpose: text in an encoding is how a secret would be carried
// past the person reading.
var encodedFixtures = map[string]bool{
	"refunds_test.go.txt:37": true, "refunds_test.go.txt:38": true, "refunds_test.go.txt:39": true, "worker.py.txt:11": true,
}

// benchMessage is 256 KiB of corpus text with a secret and an email in
// every repetition.
func benchMessage(b *testing.B) string {
	var s strings.Builder
	files, _ := filepath.Glob("testdata/fp/*")
	for s.Len() < 256<<10 {
		for _, name := range files {
			data, err := os.ReadFile(name)
			if err != nil {
				b.Fatal(err)
			}
			s.Write(data)
		}
		s.WriteString("token: gh" + "p_" + rep("a1", 18) + " for bora@checkout-web.dev\n")
	}
	return s.String()[:256<<10]
}

func BenchmarkScan(b *testing.B) {
	for name, msg := range map[string]string{
		"message":       benchMessage(b),
		"one-line":      rep("aB3+/x-", 256<<10/7),
		"digits":        rep("1234 5678 ", 256<<10/10),
		"json-one-line": jsonUsers(256 << 10),
	} {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(msg)))
			for b.Loop() {
				Scan(msg)
			}
		})
	}
}
