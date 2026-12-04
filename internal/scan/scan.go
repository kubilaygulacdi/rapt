// Package scan looks for likely secrets and personal data in the text of an
// outgoing message, so the person approving it knows where to look
// (docs/design.md §5.2). It helps that person; it is not the gate. What it
// misses (secrets split across lines, encodings, screenshots), they catch.
package scan

import (
	"cmp"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/netip"
	"net/url"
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
	{id: "azure-sas", kind: Secret, hints: []string{"sig="},
		re: regexp.MustCompile(`(?i)[?&]sig=([\w%+/=\-]{20,})`), ok: azureSAS},
	{id: "gcp-api-key", kind: Secret, hints: []string{"aiza"},
		re: regexp.MustCompile(`\bAIza[\w\-]{35}`)},
	{id: "digitalocean-token", kind: Secret, hints: []string{"_v1_"},
		re: regexp.MustCompile(`\bdo[opr]_v1_[a-f0-9]{64}\b`)},
	{id: "shopify-token", kind: Secret, hints: []string{"shp"},
		re: regexp.MustCompile(`\bshp(?:at|ss|ca|pa)_[a-fA-F0-9]{32}\b`)},
	{id: "age-secret-key", kind: Secret, hints: []string{"age-secret-key-1"},
		re: regexp.MustCompile(`\bAGE-SECRET-KEY-1[0-9A-Z]{58}\b`)},
	{id: "anthropic-key", kind: Secret, hints: []string{"sk-ant-"},
		re: regexp.MustCompile(`\bsk-ant-[\w\-]{32,}`), ok: value(mixed)},
	{id: "openai-key", kind: Secret, hints: []string{"sk-"},
		re: regexp.MustCompile(`\bsk-[\w\-]{32,}`), ok: value(mixed)},
	{id: "jwt", kind: Secret, hints: []string{"ey"},
		re: regexp.MustCompile(`\bey[\w\-]{10,}\.[\w\-]{2,}\.[\w\-]*`), ok: value(isJWT)},
	{id: "url-password", kind: Secret, hints: []string{"://"},
		re: regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9+.\-]*://[^\s:/?#@"'<>]*:([^\s/?#@"'<>]+)@[^\s/?#@"'<>]`)},
	{id: "url-password", kind: Secret, hints: []string{"@tcp(", "@unix("}, // Go's MySQL DSN, user:password@tcp(host)
		re: regexp.MustCompile(`\b[\w.\-]+:([^\s/?#@"'<>]+)@(?:tcp|unix)\(`)},
	{id: "auth-header", kind: Secret, hints: []string{"bearer", "basic"},
		re: regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+([\w\-.~+/]{16,}=*)`), ok: authHeader},
	// A line of config, NAME=value, name: value, a.b.password=value (.env,
	// YAML, .properties): its value is the rest of the line, up to " #".
	{id: "secret-assignment", kind: Secret, hints: []string{"pass", "pwd", "secret", "token", "credential", "key"},
		re: regexp.MustCompile(`(?i)^[ \t]*(?:export[ \t]+)?([\w.\-]*` + secretName + `[\w.\-]*)[ \t]*[:=][ \t]*([^\s"'` + "`" + `].*?)[ \t]*(?:[ \t]#.*)?$`),
		ok: configured},
	// name = value, name: Type = value, var name Type = value, name is value
	{id: "secret-assignment", kind: Secret, hints: []string{"pass", "pwd", "secret", "token", "credential", "key"},
		re: regexp.MustCompile(`(?i)(` + secretName + `[\w.\-]*)["']?(?:\s*:\s*[A-Za-z_][\w.\[\]<>|?]*\s*=|\s+[A-Za-z_][\w.\[\]*]*\s*=|\s*(?::=|=>|[:=])|\s+is\s)\s*` + literal),
		ok: assigned},
	// --name value, <name>value</name>; f('NAME', 'value'), env["NAME"] = "value" with a quoted value
	{id: "secret-assignment", kind: Secret, hints: []string{"pass", "pwd", "secret", "token", "credential", "key"},
		re: regexp.MustCompile(`(?i)(?:--|<)([\w.\-]*` + secretName + `[\w.\-]*)(?:\s+|>)` + literal +
			`|[(\[]\s*["']([\w.\-]*` + secretName + `[\w.\-]*)["'](?:\s*,\s*|\s*\]\s*=\s*)(?:` + quoted + `)`),
		ok: assigned},
	// curl -u user:password, docker login -p password
	{id: "secret-assignment", kind: Secret, hints: []string{"curl", "docker"},
		re: regexp.MustCompile(`\bcurl\b[^|;&]*?\s(-u|--user)[ =]["']?[^\s:"']*:([^\s"']+)|\bdocker\s+login\b[^|;&]*?\s(-p|--password)[ =](?:` + quoted + `|([^\s"'` + "`" + `;&|]+))`),
		ok: assigned},
	{id: "high-entropy", kind: Secret, re: tokens{}, ok: highEntropy},
	// Text hidden in base64 or hex: what high-entropy lets pass as base64
	// of words is how an agent would carry a secret past a person.
	{id: "encoded-text", kind: Secret, re: tokens{}, ok: encodedText},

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
	{id: "phone", kind: PII, digits: 10, // E.164, trunk-prefixed national numbers (grouped, or 0 and ten digits), North American
		re: regexp.MustCompile(`\+[1-9]\d{0,2}[ .\-]?(?:\(\d{1,4}\)|\d{1,4})(?:[ .\-]?\d{2,8}){1,4}|\(?0\d{1,4}\)?[ \-]\d{2,8}(?:[ \-]\d{2,8}){0,3}|\b0\d{10}\b|\(?[2-9]\d{2}\)?[ \-.]?[2-9]\d{2}[ \-.]\d{4}`),
		ok: phone},
	{id: "ipv4", kind: PII, digits: 4, hints: []string{"."},
		re: regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`), ok: publicIPv4},
}

// secretName is a name that holds a secret (pass on its own, not bypass);
// literal is the value assigned to it: a quoted string (with an optional b,
// r or u prefix) or a bare word.
const (
	secretName = `(?:pass(?:w(?:or)?d|phrase)|(?:[_.\-]|\b)pass\b|pwd|secret|token|credential|(?:api|access|private|signing|encryption|master)[_\-]?key)`
	quoted     = `[bru]{0,2}"([^"]*)"|[bru]{0,2}'([^']*)'|` + "`([^`]*)`"
	literal    = `(?:` + quoted + `|([^\s"'` + "`" + `,;&<)\]}]+))`
)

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
// a value: config samples ("changeme", "your_api_key"), ${VAR}, {{ x }}, <x>,
// and fmt verbs (%s in fmt.Sprintf("%s:%s@tcp(%s)/", …)).
var placeholderText = regexp.MustCompile(`(?i)^(?:password|passwd|secret|changeme|redacted|example|placeholder|dummy|null|none|nil|undefined|true|false|your[_\-].*)$|^\$\{[\w.]+\}$|^\{\{[^}]*\}\}$|^<[^<>]*>$|^%[-+# 0-9.]*[a-zA-Z]$`)

// impersonalDomains name no one: those reserved for documentation and
// testing (RFC 2606, RFC 6761), and GitHub's no-reply addresses, which exist
// to hide a person's real one.
var impersonalDomains = []string{"example.com", "example.org", "example.net", "example", "test", "invalid", "localhost", "users.noreply.github.com"}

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

// publicLabels mark values that look random but are not secret.
var publicLabels = []string{
	"h1:", "sha1-", "sha256-", "sha384-", "sha512-", "sha256:", "sha512:", // checksums: go.sum, lock-file integrity, image digests
	"ed25519:",                                                                                         // rapt's own public keys
	"ssh-ed25519 ", "ssh-rsa ", "ecdsa-sha2-nistp256 ", "ecdsa-sha2-nistp384 ", "ecdsa-sha2-nistp521 ", // SSH public keys
	"base64,", // data: URIs, such as an inline image
}

// publicID is a Stripe object id in Stripe's own shape (pi_3Mtw…, cus_Nffr…:
// a dated object's id starts with a digit, and there is no second "_"): it
// names a payment, refund or customer and grants nothing. Keys (sk_, rk_,
// whsec_), client secrets (pi_…_secret_…) and other vendors' re_…_… keys do
// not have this shape.
var publicID = regexp.MustCompile(`^(?:(?:pi|re|ch|evt|in|price|sub)_[0-9]|(?:cus|prod)_)[A-Za-z0-9]{13,}$`)

// notSecretName matches assignment names whose value describes a secret
// without being one: where it lives, what it is called, how long it lasts.
var notSecretName = regexp.MustCompile(`(?:url|uri|path|file|dir|name|type|key_?id|len|length|count|size|ttl|expiry|expires|header|prefix|endpoint|stdin)s?$`)

// reference matches a value that points at a secret instead of holding it: a
// shell variable ($UPPER_SNAKE) or substitution, a TS non-null field read,
// an env read, or an env var's ALL_CAPS_SNAKE name (words, not K7XQ_9ZPM).
var reference = regexp.MustCompile(`^\$(?:\{|\(|[A-Z_][A-Z0-9_]*$)|^[A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)+!$|^process\.env\.|^os\.Getenv\(|^[A-Z][A-Z0-9]*(?:_[A-Z][A-Z0-9]*)+$`)

var (
	pemBody   = regexp.MustCompile(`^[ \t]*[A-Za-z0-9+/=]+[ \t]*$`)         // a line of a key's base64
	pemExtra  = regexp.MustCompile(`^[ \t]*(?:[A-Za-z][\w-]*: .*)?[ \t]*$`) // armor headers and blank lines
	phoneKey  = regexp.MustCompile(`(?:tel|phone|mobile|gsm)[a-z_\-]*["']?\s*[:=]?\s*["']?$`)
	notPhone  = regexp.MustCompile(`(?:_id|order[a-z_]*)["']?\s*[:=]?\s*["']?$`)
	dateTime  = regexp.MustCompile(`\d{4}-\d{1,2}-\d{1,2}|\d{1,2}[\-./]\d{1,2}[\-./]\d{4}`)
	mobile    = regexp.MustCompile(`^0(?:5[0345]|7[1-9])`)      // Turkish and British mobile prefixes
	words     = regexp.MustCompile(`^[a-z]+(?:[-_ .][a-z]+)*$`) // ordinary lower-case words
	wordRun   = regexp.MustCompile(`[A-Z]?[a-z]{3,}`)
	yamlAlias = regexp.MustCompile(`^\*[\w.\-]+$`)
	// codeValue is a value of a line of config that is code after all: a
	// call or an index (os.environ["X"], getenv("X")), or a file path.
	codeValue = regexp.MustCompile(`^[A-Za-z_$][\w$.]*[(\[].*[)\]]$|^(?:~|\.{1,2})?/[\w.\-/]*$`)
	ident     = regexp.MustCompile(`^[A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)+$|^[A-Za-z_]+$`) // a field path or a plain name
)

// Scan returns the flags for text in reading order.
func Scan(text string) []Flag {
	on := make([]bool, len(rules))
	for i, r := range rules {
		on[i] = r.needs == nil || r.needs.MatchString(text)
	}
	var flags []Flag
	n, inKey := 0, false
	for raw := range strings.Lines(text) {
		n++
		line := strings.TrimRight(raw, "\r\n")
		first := len(flags)
		flags = scanLine(flags, line, n, on)
		// One flag per private key: every line is scanned, but a base64 line
		// of a key drops its high-entropy and encoded-text flags. The key ends at its END
		// line or the first line that is not base64, a header or blank.
		body := inKey && pemBody.MatchString(line)
		if body {
			kept := slices.DeleteFunc(flags[first:], func(f Flag) bool { return f.Rule == "high-entropy" || f.Rule == "encoded-text" })
			flags = flags[:first+len(kept)]
		}
		inKey = !strings.Contains(line, "-----END ") && (body || inKey && pemExtra.MatchString(line) ||
			slices.ContainsFunc(flags[first:], func(f Flag) bool { return f.Rule == "private-key" }))
	}
	return flags
}

func scanLine(flags []Flag, line string, n int, on []bool) []Flag {
	digits, lower := digitRun(line), strings.ToLower(line)
	var taken []bool // bytes an earlier flag took
	first := len(flags)
	for i, r := range rules {
		if !on[i] || digits < r.digits || !hinted(lower, r.hints) {
			continue
		}
		for _, m := range r.re.FindAllStringSubmatchIndex(line, -1) {
			s, e := span(m)
			if s == e || taken != nil && slices.Contains(taken[s:e], true) || r.ok != nil && !r.ok(line, m) || placeholder(line[s:e], r.kind) {
				continue
			}
			if taken == nil {
				taken = make([]bool, len(line))
			}
			for j := s; j < e; j++ {
				taken[j] = true
			}
			flags = append(flags, Flag{Line: n, Col: s, Kind: r.kind, Rule: r.id, Excerpt: mask(line[s:e])}) // Col is the byte offset for now
		}
	}
	slices.SortStableFunc(flags[first:], func(a, b Flag) int { return cmp.Compare(a.Col, b.Col) })
	col, at := 1, 0 // count runes once along the line, not from its start for every flag
	for i := first; i < len(flags); i++ {
		col += utf8.RuneCountInString(line[at:flags[i].Col])
		at, flags[i].Col = flags[i].Col, col
	}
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

func placeholder(v string, kind Kind) bool {
	if placeholders[unspace.Replace(v)] || placeholderText.MatchString(v) {
		return true
	}
	// A secret where one character makes up over half: xxxx…, ****. Not
	// personal data: +90 555 555 55 55 is a real number.
	n := counts(v)
	return kind == Secret && slices.Max(n[:])*2 > len(v)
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
// reference, a placeholder, a URL or ordinary words, that is high-entropy or
// long.
func assigned(line string, m []int) bool {
	s, e := span(m)
	g := 2 // the name is the first submatch that took part
	for m[g] < 0 {
		g += 2
	}
	v, name := line[s:e], strings.ToLower(line[m[g]:m[g+1]])
	var quote byte
	if s > 0 {
		quote = line[s-1]
	}
	// A JSON string ("name": "value") never expands a variable or names
	// one, and single quotes never expand $X.
	json := quote == '"' && strings.HasPrefix(line[m[g+1]:], `"`)
	ref := !json && !(quote == '\'' && v[0] == '$') && reference.MatchString(v)
	if len(v) < 8 || notSecretName.MatchString(name) || words.MatchString(v) || ref || strings.Contains(v, "://") {
		return false
	}
	// A command's flag (curl -u, docker login -p) takes a value, not code.
	if strings.IndexByte("\"'`", quote) < 0 && name[0] != '-' && (strings.ContainsAny(v, "([{<") || ident.MatchString(v) || strings.IndexByte("*/-?", v[0]) >= 0) {
		return false // code: a call, an index, a name, a field path, a dereference, a path, a flag, ${X:-…}
	}
	return len(v) >= 20 || entropy(v) >= 2.5
}

// configured confirms the value of a line of config, NAME=value or name:
// value: not a reference, a placeholder, a URL, ordinary words, a field
// path, a plain lower- or upper-case name, a file path, a call or an
// index (os.environ["X"]), or text with a blank (prose, such as "Token:
// refreshed hourly."); not a line of code, which ends in
// ',', ';' or '{' (an object's or a struct's field) or declares a type
// (name: Type = value), nor a YAML alias (*name). Brackets, a leading * /
// - ? and the characters , ; & ) ] } in it do not make it code: the rest
// of the line is the value. Then it is high-entropy or long.
func configured(line string, m []int) bool {
	name, v := strings.ToLower(line[m[2]:m[3]]), line[m[4]:m[5]]
	switch {
	case len(v) < 8 || notSecretName.MatchString(name) || words.MatchString(v) || reference.MatchString(v) || strings.Contains(v, "://"),
		strings.ContainsAny(v, " \t") || strings.ContainsAny(v[len(v)-1:], ",;{") || yamlAlias.MatchString(v) || codeValue.MatchString(v),
		ident.MatchString(v) && (!strings.ContainsFunc(v, unicode.IsUpper) || !strings.ContainsFunc(v, unicode.IsLower) || strings.Contains(v, ".")):
		return false
	}
	return len(v) >= 20 || entropy(v) >= 2.5
}

// authHeader confirms a Bearer or Basic credential: one in an Authorization
// header, or one shaped like a token (a digit, or both cases), not prose
// such as "basic end-to-end-encryption" or "HTTP/2-based-streaming".
func authHeader(line string, m []int) bool {
	s, e := span(m)
	v := line[s:e]
	return opaque(v) && !wordy(v) && (strings.Contains(strings.ToLower(line[max(0, m[0]-32):m[0]]), "authorization") ||
		strings.ContainsFunc(v, unicode.IsDigit) || strings.ContainsFunc(v, unicode.IsUpper) && strings.ContainsFunc(v, unicode.IsLower))
}

// azureSAS confirms a shared access signature: sig= in a URL that also has
// sv=, whose URL-decoded value is as long as a base64 HMAC-SHA256.
func azureSAS(line string, m []int) bool {
	s, e := span(m)
	sig, err := url.QueryUnescape(line[s:e])
	return err == nil && len(sig) >= 40 && strings.Contains(line[max(0, s-512):s], "sv=")
}

// highEntropy confirms a random-looking string: mixed case (so hex SHAs,
// UUIDs and ULIDs pass), not camelCase words, not base64 of text, not a
// labelled checksum.
func highEntropy(line string, m []int) bool {
	v := strings.TrimRight(line[m[0]:m[1]], "=")
	if len(v) < 22 || !strings.ContainsFunc(v, unicode.IsUpper) || !strings.ContainsFunc(v, unicode.IsLower) ||
		entropy(v) < 3.5 || wordy(v) || textBase64(v) || alphabet(v) {
		return false
	}
	if publicID.MatchString(v) {
		return false
	}
	before := strings.ToLower(line[max(0, m[0]-24):m[0]])
	return !slices.ContainsFunc(publicLabels, func(l string) bool { return strings.HasSuffix(before, l) || strings.HasPrefix(v, l) })
}

// encodedText confirms text in an encoding: base64 of 24 or more
// characters, or hex of 32 or more, that decodes to text, not labelled as
// public (a data: URI, a public key).
func encodedText(line string, m []int) bool {
	v := strings.TrimRight(line[m[0]:m[1]], "=")
	before := strings.ToLower(line[max(0, m[0]-24):m[0]])
	if slices.ContainsFunc(publicLabels, func(l string) bool { return strings.HasSuffix(before, l) || strings.HasPrefix(v, l) }) {
		return false
	}
	if len(v) >= 32 && len(v)%2 == 0 && strings.Trim(v, "0123456789abcdefABCDEF") == "" {
		b, err := hex.DecodeString(v)
		return err == nil && isText(b)
	}
	return len(v) >= 24 && textBase64(v)
}

// alphabet reports whether v is mostly runs of consecutive characters, as in
// an alphabet constant (ABC…Zabc…z0…9).
func alphabet(v string) bool {
	next := 0
	for i := 1; i < len(v); i++ {
		if v[i] == v[i-1]+1 {
			next++
		}
	}
	return next*5 >= len(v)*4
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
	return err == nil && isText(b)
}

// isText reports whether b is UTF-8 text: no control but line ends and tabs.
func isText(b []byte) bool {
	return utf8.Valid(b) && !strings.ContainsFunc(string(b), func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\r'
	})
}

// opaque reports whether v is a token rather than a name (ACCESS_TOKEN, a.b).
func opaque(v string) bool { return !ident.MatchString(v) && entropy(v) >= 3 }

func mixed(v string) bool {
	return strings.ContainsFunc(v, unicode.IsUpper) && strings.ContainsFunc(v, unicode.IsLower) && strings.ContainsFunc(v, unicode.IsDigit)
}

func personalEmail(line string, m []int) bool {
	v, before := line[m[0]:m[1]], line[max(0, m[0]-256):m[0]]
	at := strings.LastIndexByte(v, '@')
	host := strings.ToLower(v[at+1:])
	if strings.EqualFold(v[:at], "git") || strings.HasSuffix(before, "ssh ") || // SSH remotes and logins
		slices.ContainsFunc(impersonalDomains, func(d string) bool { return host == d || strings.HasSuffix(host, "."+d) }) {
		return false
	}
	// A URL's own scheme://user@host or scheme://user:password@host is no
	// address (url-password flags the password); an email after a URL is.
	if u, ok := strings.CutSuffix(before, ":"); ok {
		before = u[:strings.LastIndexAny(u, "/@?#:\"',;<>()=& \t")+1]
	}
	return !strings.HasSuffix(before, "://")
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
	v, d := line[s:e], digitRun(line[s:e]) // a match is digits and separators only
	if d < 10 || d > 15 || dateTime.MatchString(v) || e < len(line) && line[e] == ':' {
		return false // a date or a time of day
	}
	if v[0] == '0' && len(v) == 11 && !strings.ContainsAny(v, " -") {
		// 0 and ten digits, unformatted: an order or invoice number unless
		// shaped like a mobile number or given to a phone key (not *_id).
		before := strings.ToLower(line[max(0, s-24):s])
		return mobile.MatchString(v) || phoneKey.MatchString(before) && !notPhone.MatchString(before)
	}
	return true
}

func publicIPv4(line string, m []int) bool {
	s, e := m[0], m[1]
	if s > 0 && line[s-1] == '.' || e+1 < len(line) && line[e] == '.' && isDigit(line[e+1]) {
		return false // part of a longer dotted number, such as a version
	}
	if strings.HasSuffix(strings.ToLower(strings.TrimRight(line[max(0, s-24):s], " \t\"'(=:")), "version") {
		return false // version 2.1.0.3, AssemblyVersion("1.0.0.0")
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
