// Package scan looks for likely secrets and personal data in the text of an
// outgoing message, so the person approving it knows where to look
// (docs/design.md §5.2). It helps that person; it is not the gate. What it
// misses (secrets split across lines, encodings, screenshots), they catch.
package scan

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Kind says what a flag is about.
type Kind string

const (
	Secret Kind = "secret" // a credential: a key, token, password or private key
	PII    Kind = "pii"    // personal data: an email, phone, IBAN, card, national id or IP
)

// Flag marks one likely secret or piece of personal data. It never holds the
// value: flags are shown next to the message and written to the audit log,
// so Excerpt keeps at most 4 leading characters and the length.
type Flag struct {
	Line    int    // 1-based
	Col     int    // 1-based, in runes
	Kind    Kind   // Secret or PII
	Rule    string // a stable id, such as "aws-access-key" or "email"
	Excerpt string // masked, such as "ghp_…(40)"
}

// A rule finds candidates with a regular expression (RE2, so matching is
// linear in the input) or a scanner, and confirms them with ok. The value is the last
// submatch that took part, or else the whole match.
type rule struct {
	id     string
	kind   Kind
	re     finder
	hints  []string       // skip a line whose lower-cased text holds none of these
	digits int            // skip a line with no run of this many digits (and separators)
	needs  *regexp.Regexp // skip the rule unless the whole text matches this
	ok     func(line string, m []int) bool
}

// The rules, most specific first: a rule never flags a span an earlier one
// took, so a GitHub token is "github-token" and not also "high-entropy".
var rules = []rule{
	{id: "gcp-service-account", kind: Secret, hints: []string{`"private_key"`},
		needs: regexp.MustCompile(`"type"\s*:\s*"service_account"`),
		re:    regexp.MustCompile(`"private_key"\s*:\s*"((?:[^"\\]|\\.){20,})"`)},
	{id: "private-key", kind: Secret, hints: []string{"private key"},
		re: regexp.MustCompile(`-----BEGIN[A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`)},
	{id: "aws-access-key", kind: Secret, hints: []string{"akia", "asia"},
		re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{id: "aws-secret-key", kind: Secret, hints: []string{"secret"},
		re: regexp.MustCompile(`(?i)(?:aws[\w.\-]{0,16}secret|secret[_\-]?access)[\w.\-]{0,16}["']?\s*(?::=|=>|[:=])\s*["']?([A-Za-z0-9/+]{40})(?:[^A-Za-z0-9/+=]|$)`)},
	{id: "azure-storage-key", kind: Secret, hints: []string{"accountkey="},
		re: regexp.MustCompile(`(?i)AccountKey=([A-Za-z0-9+/]{40,}={0,2})`)},
	{id: "github-token", kind: Secret, hints: []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"},
		re: regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_\w{40,})\b`)},
	{id: "gitlab-token", kind: Secret, hints: []string{"glpat-"},
		re: regexp.MustCompile(`\bglpat-[\w\-]{20,}`)},
	{id: "slack-webhook", kind: Secret, hints: []string{"hooks.slack.com"},
		re: regexp.MustCompile(`https://hooks\.slack\.com/(?:services|workflows)/[\w/\-]{20,}`)},
	{id: "slack-token", kind: Secret, hints: []string{"xox"},
		re: regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9\-]{10,}`)},
	{id: "stripe-key", kind: Secret, hints: []string{"_live_"},
		re: regexp.MustCompile(`\b[rs]k_live_[A-Za-z0-9]{16,}`)},
	{id: "anthropic-key", kind: Secret, hints: []string{"sk-ant-"},
		re: regexp.MustCompile(`\bsk-ant-[\w\-]{32,}`), ok: value(mixed)},
	{id: "openai-key", kind: Secret, hints: []string{"sk-"},
		re: regexp.MustCompile(`\bsk-[\w\-]{32,}`), ok: value(mixed)},
	{id: "jwt", kind: Secret, hints: []string{"ey"},
		re: regexp.MustCompile(`\bey[\w\-]{10,}\.[\w\-]{2,}\.[\w\-]*`), ok: value(isJWT)},
	{id: "url-password", kind: Secret, hints: []string{"://"},
		re: regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9+.\-]*://[^\s:/?#@"'<>]*:([^\s/?#@"'<>]+)@[^\s/?#@"'<>]`)},
	{id: "auth-header", kind: Secret, hints: []string{"bearer", "basic"},
		re: regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+([\w\-.~+/]{16,}=*)`), ok: value(opaque)},
	{id: "secret-assignment", kind: Secret, hints: []string{"pass", "pwd", "secret", "token", "credential", "key"},
		re: regexp.MustCompile(`(?i)((?:passw(?:or)?d|passphrase|pwd|secret|token|credential|(?:api|access|private|signing|encryption|master)[_\-]?key)[\w.\-]*)["']?\s*(?::=|=>|[:=])\s*(?:"([^"]*)"|'([^']*)'|` + "`([^`]*)`" + `|([^\s"'` + "`" + `,;&)\]}]+))`),
		ok: assigned},
	{id: "high-entropy", kind: Secret, re: tokens{}, ok: highEntropy},

	{id: "email", kind: PII, hints: []string{"@"},
		re: regexp.MustCompile(`\b[\w.%+\-]+@[A-Za-z0-9\-]+(?:\.[A-Za-z0-9\-]+)*\.[A-Za-z]{2,}\b`), ok: personalEmail},
	{id: "card", kind: PII, digits: 13, // the major networks start with 2 to 6
		re: regexp.MustCompile(`\b(?:[2-6]\d{12,18}|[2-6]\d{3}(?:[ \-]\d{4}){3}(?:[ \-]\d{3})?|3\d{3}[ \-]\d{6}[ \-]\d{5})\b`), ok: value(card)},
	{id: "iban", kind: PII, digits: 8,
		re: regexp.MustCompile(`\b[A-Z]{2}\d{2}(?: ?[A-Z0-9]{4}){2,7}(?: ?[A-Z0-9]{1,3})?\b`), ok: value(iban)},
	{id: "us-ssn", kind: PII, digits: 9, hints: []string{"-"},
		re: regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`), ok: value(ssn)},
	{id: "tr-tckn", kind: PII, digits: 11,
		re: regexp.MustCompile(`\b[1-9]\d{10}\b`), ok: value(tckn)},
	{id: "phone", kind: PII, digits: 10, // E.164, trunk-prefixed national numbers, North American
		re: regexp.MustCompile(`\+[1-9]\d{0,2}[ .\-]?(?:\(\d{1,4}\)|\d{1,4})(?:[ .\-]?\d{2,8}){1,4}|\(?0\d{1,4}\)?[ \-]\d{2,8}(?:[ \-]\d{2,8}){0,3}|\(?[2-9]\d{2}\)?[ \-.]?[2-9]\d{2}[ \-.]\d{4}`),
		ok: phone},
	{id: "ipv4", kind: PII, digits: 4, hints: []string{"."},
		re: regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`), ok: publicIPv4},
}

// Allowances. Each is a value or range that documentation and tests use in
// place of a real one, so flagging it would only teach people to wave flags
// through. Keys are compared with spaces and dashes removed.
var placeholders = map[string]bool{
	"AKIAIOSFODNN7EXAMPLE":                     true, // AWS's documented example access key id
	"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY": true, // AWS's documented example secret key
	"4242424242424242":                         true, // Stripe's test Visa card
	"4111111111111111":                         true, // the test Visa card most processors document
	"5555555555554444":                         true, // Stripe's test Mastercard
	"378282246310005":                          true, // Stripe's test American Express card
	"123456789":                                true, // 123-45-6789, the textbook sample SSN
	"078051120":                                true, // 078-05-1120, the SSN printed on a 1938 wallet insert and voided
}

var unspace = strings.NewReplacer(" ", "", "-", "")

// placeholderText matches words and template references that stand in for
// a value: config samples ("changeme", "your_api_key"), ${VAR}, {{ x }}, <x>.
var placeholderText = regexp.MustCompile(`(?i)^(?:password|passwd|secret|changeme|redacted|example|placeholder|dummy|null|none|nil|undefined|true|false|your[_\-].*)$|^\$\{[\w.]+\}$|^\{\{[^}]*\}\}$|^<[^<>]*>$`)

// exampleDomains are reserved for documentation and testing (RFC 2606, RFC
// 6761), so an address there, or under them, names no one.
var exampleDomains = []string{"example.com", "example.org", "example.net", "example", "test", "invalid", "localhost"}

// nonPublicIPv4 lists the ranges netip's own predicates (private, loopback,
// link-local, multicast) miss and that point at no person.
var nonPublicIPv4 = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT, shared by many
	netip.MustParsePrefix("192.0.2.0/24"),    // RFC 5737 documentation
	netip.MustParsePrefix("198.51.100.0/24"), // RFC 5737 documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // RFC 5737 documentation
	netip.MustParsePrefix("198.18.0.0/15"),   // RFC 2544 benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, and the broadcast address
}

// hashLabels mark checksums and public keys (go.sum's h1:, lock-file
// integrity, image digests, poke's own key and fingerprint forms): random
// to look at, but not secret.
var hashLabels = []string{"h1:", "sha1-", "sha256-", "sha384-", "sha512-", "sha256:", "sha512:", "ed25519:"}

// notSecretName matches assignment names whose value describes a secret
// without being one: where it lives, what it is called, how long it lasts.
var notSecretName = regexp.MustCompile(`(?:url|uri|path|file|dir|name|type|id|len|length|count|size|ttl|expiry|expires|header|prefix|endpoint)s?$`)

var (
	words   = regexp.MustCompile(`^[a-z]+(?:[-_ .][a-z]+)*$`) // ordinary lower-case words
	wordRun = regexp.MustCompile(`[A-Z]?[a-z]{3,}`)
	ident   = regexp.MustCompile(`^[A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)+$|^[A-Za-z_]+$`) // a field path or a plain name
)

// Scan returns the flags for text in reading order.
func Scan(text string) []Flag {
	on := make([]bool, len(rules))
	for i, r := range rules {
		on[i] = r.needs == nil || r.needs.MatchString(text)
	}
	var flags []Flag
	n := 0
	for raw := range strings.Lines(text) {
		n++
		flags = scanLine(flags, strings.TrimRight(raw, "\r\n"), n, on)
	}
	return flags
}

func scanLine(flags []Flag, line string, n int, on []bool) []Flag {
	digits, lower := digitRun(line), strings.ToLower(line)
	var taken [][2]int
	first := len(flags)
	for i, r := range rules {
		if !on[i] || digits < r.digits || !hinted(lower, r.hints) {
			continue
		}
		for _, m := range r.re.FindAllStringSubmatchIndex(line, -1) {
			s, e := span(m)
			overlaps := slices.ContainsFunc(taken, func(t [2]int) bool { return s < t[1] && t[0] < e })
			if s == e || overlaps || r.ok != nil && !r.ok(line, m) || placeholder(line[s:e]) {
				continue
			}
			taken = append(taken, [2]int{s, e})
			flags = append(flags, Flag{Line: n, Col: utf8.RuneCountInString(line[:s]) + 1, Kind: r.kind, Rule: r.id, Excerpt: mask(line[s:e])})
		}
	}
	slices.SortStableFunc(flags[first:], func(a, b Flag) int { return cmp.Compare(a.Col, b.Col) })
	return flags
}

// mask keeps at most 4 leading characters, a quarter of a short value, and
// only printable ASCII ones, then "…" and the length in runes.
func mask(v string) string {
	n, keep := utf8.RuneCountInString(v), 0
	for keep < min(4, n/4) && v[keep] > ' ' && v[keep] < 0x7f {
		keep++
	}
	return v[:keep] + "…(" + strconv.Itoa(n) + ")"
}

func placeholder(v string) bool {
	if placeholders[unspace.Replace(v)] || placeholderText.MatchString(v) {
		return true
	}
	n := counts(v) // one character making up over half the value: xxxx…, ****
	return slices.Max(n[:])*2 > len(v)
}

type finder interface {
	FindAllStringSubmatchIndex(s string, n int) [][]int
}

// tokens finds runs of 20 or more base64 or name characters ([\w+/-]) and
// their '=' padding. It does what a regular expression would, faster.
type tokens struct{}

func (tokens) FindAllStringSubmatchIndex(line string, _ int) (spans [][]int) {
	for i, j := 0, 0; i < len(line); i = j + 1 {
		for j = i; j < len(line) && (isAlnum(line[j]) || strings.IndexByte("_+/-", line[j]) >= 0); j++ {
		}
		if j-i >= 20 {
			k := j
			for k < len(line) && line[k] == '=' {
				k++
			}
			spans = append(spans, []int{i, k})
		}
	}
	return spans
}

func value(f func(string) bool) func(string, []int) bool {
	return func(line string, m []int) bool { s, e := span(m); return f(line[s:e]) }
}

func span(m []int) (int, int) {
	for i := len(m) - 2; i >= 2; i -= 2 {
		if m[i] >= 0 {
			return m[i], m[i+1]
		}
	}
	return m[0], m[1]
}

func isJWT(v string) bool {
	head, _, _ := strings.Cut(v, ".")
	b, err := base64.RawURLEncoding.DecodeString(head)
	var h map[string]any
	return err == nil && json.Unmarshal(b, &h) == nil && h["alg"] != nil
}

// assigned confirms a secret-assignment value: a literal, not code, a
// placeholder, a URL or ordinary words, that is high-entropy or long.
func assigned(line string, m []int) bool {
	s, e := span(m)
	v, name := line[s:e], strings.ToLower(line[m[2]:m[3]])
	if len(v) < 8 || notSecretName.MatchString(name) || words.MatchString(v) || strings.Contains(v, "://") {
		return false
	}
	quoted := s > 0 && strings.IndexByte("\"'`", line[s-1]) >= 0
	if !quoted && (strings.ContainsAny(v, "([{<") || ident.MatchString(v)) {
		return false // code: a call, an index, a name or a field path
	}
	return len(v) >= 20 || entropy(v) >= 2.5
}

// highEntropy confirms a random-looking string: mixed case (so hex SHAs,
// UUIDs and ULIDs pass), not camelCase words, not base64 of text, not a
// labelled checksum.
func highEntropy(line string, m []int) bool {
	v := strings.TrimRight(line[m[0]:m[1]], "=")
	if len(v) < 20 || !strings.ContainsFunc(v, unicode.IsUpper) || !strings.ContainsFunc(v, unicode.IsLower) ||
		entropy(v) < 3.5 || wordy(v) || textBase64(v) {
		return false
	}
	before := strings.ToLower(line[max(0, m[0]-8):m[0]])
	return !slices.ContainsFunc(hashLabels, func(l string) bool { return strings.HasSuffix(before, l) || strings.HasPrefix(v, l) })
}

// entropy is the Shannon entropy of v in bits per byte.
func entropy(v string) float64 {
	h := 0.0
	for _, c := range counts(v) {
		if c > 0 {
			p := float64(c) / float64(len(v))
			h -= p * math.Log2(p)
		}
	}
	return h
}

// wordy reports whether at least half of v is runs of three or more
// lower-case letters holding a vowel (with a leading capital), as in
// camelCase or kebab-case names; random strings seldom are.
func wordy(v string) bool {
	covered := 0
	for _, w := range wordRun.FindAllString(v, -1) {
		if strings.ContainsAny(w, "aeiouy") {
			covered += len(w)
		}
	}
	return covered*2 >= len(v)
}

// textBase64 reports whether v decodes as base64 to text, as base64 of
// ordinary words does and a random key does not.
func textBase64(v string) bool {
	enc := base64.RawStdEncoding
	if strings.ContainsAny(v, "-_") {
		enc = base64.RawURLEncoding
	}
	b, err := enc.DecodeString(v)
	return err == nil && utf8.Valid(b) && !strings.ContainsFunc(string(b), func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\r'
	})
}

// opaque reports whether v is a token rather than a name (ACCESS_TOKEN, a.b).
func opaque(v string) bool { return !ident.MatchString(v) && entropy(v) >= 3 }

func mixed(v string) bool {
	return strings.ContainsFunc(v, unicode.IsUpper) && strings.ContainsFunc(v, unicode.IsLower) && strings.ContainsFunc(v, unicode.IsDigit)
}

func personalEmail(line string, m []int) bool {
	v := line[m[0]:m[1]]
	at := strings.LastIndexByte(v, '@')
	host := strings.ToLower(v[at+1:])
	if strings.EqualFold(v[:at], "git") || // git@host:org/repo, an SSH remote
		slices.ContainsFunc(exampleDomains, func(d string) bool { return host == d || strings.HasSuffix(host, "."+d) }) {
		return false
	}
	start := strings.LastIndexAny(line[:m[0]], " \t") + 1
	return !strings.Contains(line[start:m[0]], "://") // a URL's user:password@host is url-password's
}

func card(v string) bool {
	d := unspace.Replace(v)
	sum := 0
	for i := range len(d) {
		x := int(d[len(d)-1-i] - '0')
		if i%2 == 1 {
			if x *= 2; x > 9 {
				x -= 9
			}
		}
		sum += x
	}
	return sum%10 == 0
}

func iban(v string) bool {
	if mod97(strings.ReplaceAll(v, " ", "")) {
		return true
	}
	// A capitalised word after the number can pass for its last group.
	i := strings.LastIndexByte(v, ' ')
	return i > 0 && mod97(strings.ReplaceAll(v[:i], " ", ""))
}

func mod97(v string) bool {
	if len(v) < 15 || len(v) > 34 {
		return false
	}
	r := 0
	for _, c := range v[4:] + v[:4] {
		if isDigit(byte(c)) {
			r = (r*10 + int(c-'0')) % 97
		} else {
			r = (r*100 + int(c-'A') + 10) % 97
		}
	}
	return r == 1
}

func ssn(v string) bool {
	area, group, serial := v[:3], v[4:6], v[7:]
	return area != "000" && area != "666" && area[0] != '9' && group != "00" && serial != "0000"
}

func tckn(v string) bool {
	var d [11]int
	for i := range d {
		d[i] = int(v[i] - '0')
	}
	odd, even := d[0]+d[2]+d[4]+d[6]+d[8], d[1]+d[3]+d[5]+d[7]
	return ((odd*7-even)%10+10)%10 == d[9] && (odd+even+d[9])%10 == d[10]
}

func phone(line string, m []int) bool {
	s, e := m[0], m[1]
	if s > 0 && (isAlnum(line[s-1]) || line[s-1] == '+' || line[s-1] == '.') || e < len(line) && isAlnum(line[e]) {
		return false
	}
	d := digitRun(line[s:e]) // a match is digits and separators only
	return d >= 10 && d <= 15
}

func publicIPv4(line string, m []int) bool {
	s, e := m[0], m[1]
	if s > 0 && line[s-1] == '.' || e+1 < len(line) && line[e] == '.' && isDigit(line[e+1]) {
		return false // part of a longer dotted number, such as a version
	}
	a, err := netip.ParseAddr(line[s:e])
	if err != nil || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsMulticast() {
		return false
	}
	return !slices.ContainsFunc(nonPublicIPv4, func(p netip.Prefix) bool { return p.Contains(a) })
}

func hinted(lower string, hints []string) bool {
	return len(hints) == 0 || slices.ContainsFunc(hints, func(h string) bool { return strings.Contains(lower, h) })
}

func counts(v string) (n [256]int) {
	for i := range len(v) {
		n[v[i]]++
	}
	return n
}

// digitRun is the most digits in a run of digits and the separators numbers
// are written with, so a line of hashes does not wake the number rules.
func digitRun(s string) int {
	best, cur := 0, 0
	for i := range len(s) {
		switch {
		case isDigit(s[i]):
			cur++
			best = max(best, cur)
		case strings.IndexByte(" ().+-", s[i]) < 0:
			cur = 0
		}
	}
	return best
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }
func isAlnum(c byte) bool { return isDigit(c) || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }
