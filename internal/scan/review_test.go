package scan

// Regression tests from the independent review of PR #13. Each states the
// behaviour a person would expect; each failed on the first version. Every
// secret-like value is built from parts at run time; none is a real
// credential.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	mrand "math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func hexFixture() string { // single-case: only a secret name can flag it
	d := sha256.Sum256([]byte("poke review fixture"))
	return hex.EncodeToString(d[:])
}

func randB64(r *mrand.Rand, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.UintN(256))
	}
	return base64.StdEncoding.EncodeToString(b)
}

func hasFlag(flags []Flag, rule string, kind Kind) bool {
	for _, f := range flags {
		if (rule == "" || f.Rule == rule) && (kind == "" || f.Kind == kind) {
			return true
		}
	}
	return false
}

// F2. The "://" check in personalEmail excuses every email that follows a URL
// in the same whitespace-free chunk, not just a URL's own user@host.
func TestReviewEmailAfterURLIsMissed(t *testing.T) {
	email := "jane.doe" + "@" + "corp-mail.io"
	for name, text := range map[string]string{
		"minified JSON": `{"id":7,"avatar_url":"https://cdn.corp-mail.io/a.png","email":"` + email + `"}`,
		"CSV row":       `7,Jane Doe,https://janedoe.dev,` + email + `,+90 532 000 00 00`,
		"URL query":     `GET https://api.internal.net/v1/customers?email=` + email + ` -> 500`,
		"after a link":  `see https://wiki.internal.net/x,` + email,
	} {
		if got := Scan(text); !hasFlag(got, "email", PII) {
			t.Errorf("%s: no email flag in %q (got %+v)", name, text, got)
		}
	}
}

// F3. secret-assignment only sees name<op>value. A single-case secret (hex)
// or a password then gets no flag at all in very common forms.
func TestReviewSecretAssignmentForms(t *testing.T) {
	hx, pw := hexFixture(), "Tr0ub4dor"+"&3x"
	for name, text := range map[string]string{
		"TS typed const":       `const webhookSecret: string = "` + hx + `";`,
		"Python annotated":     `WEBHOOK_SECRET: str = "` + hx + `"`,
		"Kotlin val":           `val password: String = "` + pw + `"`,
		"Go typed var":         `var signingKey string = "` + hx + `"`,
		"Python bytes":         `SECRET_KEY = b"` + hx + `"`,
		".env DB_PASS":         `DB_PASS=` + pw,
		"nodemailer pass":      `auth: { user: "mailer", pass: "` + pw + `" },`,
		"CLI flag with space":  `mysql -h db -u root --password ` + pw + ` app`,
		"PHP define":           `define('DB_PASSWORD', '` + pw + `');`,
		"Go Setenv":            `os.Setenv("WEBHOOK_SECRET", "` + hx + `")`,
		"Python environ":       `os.environ["API_KEY"] = "` + hx + `"`,
		"XML element":          `<password>` + pw + `</password>`,
		"Go MySQL DSN":         `dsn := "app:` + pw + `@tcp(db:3306)/app"`,
		"Vault AppRole secret": `secret_id: ` + hx[:8] + "-" + hx[8:12] + "-" + hx[12:16] + "-" + hx[16:20] + "-" + hx[20:32],
	} {
		if got := Scan(text); !hasFlag(got, "", Secret) {
			t.Errorf("%s: no secret flag in %q", name, text)
		}
	}
}

// F4. secret-assignment flags references to a secret, not secrets: shell
// variables, command substitution, parameter defaults, TS non-null env reads,
// Go pointer derefs and quoted env-var names. These sit in every deploy script.
func TestReviewSecretAssignmentFlagsReferences(t *testing.T) {
	for _, text := range []string{
		`export PGPASSWORD=$DB_PASSWORD`,
		`PGPASSWORD="$DB_PASSWORD" psql -h db -U app`,
		`API_KEY="$(cat /run/secrets/api_key)"`,
		`POSTGRES_PASSWORD: "${POSTGRES_PASSWORD:-postgres}"`,
		`: "${DEPLOY_TOKEN:?DEPLOY_TOKEN must be set}"`,
		`const webhookSecret = process.env.WEBHOOK_SECRET!;`,
		`		Password: *password,`,
		`const tokenEnv = "CORE_API_TOKEN"`,
		`TOKEN_ENV_VAR = "CORE_API_TOKEN"`,
		`PWD=/home/bora/src/core-api`,
	} {
		if got := Scan(text); len(got) > 0 {
			t.Errorf("Scan(%q) = %+v, want no flags", text, got)
		}
	}
}

// F5. Azure SAS signatures have no rule; high-entropy sees only the pieces
// between %2B/%2F/%3D, so some SAS URLs (full bearer credentials) pass.
func TestReviewAzureSASIsCaught(t *testing.T) {
	r := mrand.New(mrand.NewPCG(7, 9))
	missed := 0
	for range 500 {
		sig := url.QueryEscape(randB64(r, 32))
		u := "https://acct.blob.core.windows.net/exports/q3.csv?sv=2022-11-02&ss=b&srt=o&sp=r" +
			"&se=2026-12-01T00:00:00Z&spr=https&sig=" + sig
		if !hasFlag(Scan(u), "", Secret) {
			missed++
		}
	}
	if missed > 0 {
		t.Errorf("%d of 500 SAS URLs got no secret flag", missed)
	}
}

// F6. Prose, dates and versions read as credentials or PII.
func TestReviewFalsePositivesInProseAndLogs(t *testing.T) {
	for _, text := range []string{
		"This adds basic request/response-logging to the client.",
		"We only support basic end-to-end-encryption today.",
		"Prefer a bearer token-based-authentication flow.",
		"retried between 05-11-2026 14:23 and 05-11-2026 14:31",
		"+2026-11-13 12:00:01 INFO worker started",
		`[assembly: AssemblyVersion("1.0.0.0")]`,
		"bumped the extension to version 2.1.0.3",
	} {
		if got := Scan(text); len(got) > 0 {
			t.Errorf("Scan(%q) = %+v, want no flags", text, got)
		}
	}
}

// F7. Common public ids and keys hit high-entropy or email.
func TestReviewFalsePositivesOnIDsAndPublicKeys(t *testing.T) {
	r := mrand.New(mrand.NewPCG(1, 1))
	wire := append([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20"), make([]byte, 32)...)
	for i := 19; i < len(wire); i++ {
		wire[i] = byte(r.UintN(256))
	}
	png := base64.StdEncoding.EncodeToString(append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), []byte(randB64(r, 30))...))
	for _, text := range []string{
		"refund " + "re_" + "3QbJ4hLkdIwHu7ix0Q8x6uKn" + " for " + "pi_" + "3QbJ4hLkdIwHu7ix28a3tqPa",
		"build id " + "V1StGXR8" + "_Z5jdHi6B-myT",
		"deploy key: ssh-ed25519 " + base64.StdEncoding.EncodeToString(wire) + " ci@runner",
		`background: url("data:image/png;base64,` + png + `");`,
		`const base62 = "` + "ABCDEFGHIJKLMNOPQRSTUVWXYZ" + "abcdefghijklmnopqrstuvwxyz" + "0123456789" + `"`,
		"ssh deploy" + "@" + "prod-1.internal.net 'systemctl restart api'",
		"Co-authored-by: Bora <bora" + "@" + "users.noreply.github.com>",
	} {
		if got := Scan(text); len(got) > 0 {
			t.Errorf("Scan(%q) = %+v, want no flags", text, got)
		}
	}
}

// F8. The "mostly one character" allowance was meant for xxxx/**** secrets
// but applies to PII too, so real numbers with a repeated digit are excused.
func TestReviewMostlyOneCharExcusesPII(t *testing.T) {
	ibanCompact := strings.ReplaceAll(makeIBAN("TR", "000100"+"0000000001234567"), " ", "")
	for name, c := range map[string]struct{ text, rule string }{
		"golden mobile number": {"call +90 555 555 " + "55 55", "phone"},
		"compact TR IBAN":      {`"iban":"` + ibanCompact + `"`, "iban"},
	} {
		if got := Scan(c.text); !hasFlag(got, c.rule, PII) {
			t.Errorf("%s: no %s flag in %q", name, c.rule, c.text)
		}
	}
}

// F9. One pasted PEM key yields a flag per body line, each keeping 4 leading
// characters: the audit log gets ~100 characters of the key, not 4.
func TestReviewOnePEMKeyRevealsFourCharsPerLine(t *testing.T) {
	r := mrand.New(mrand.NewPCG(5, 6))
	lines := []string{"-----BEGIN RSA " + "PRIVATE KEY-----"}
	for range 25 {
		lines = append(lines, randB64(r, 48))
	}
	lines = append(lines, "-----END RSA "+"PRIVATE KEY-----")
	revealed := 0
	flags := Scan(strings.Join(lines, "\n"))
	for _, f := range flags {
		prefix, _, _ := strings.Cut(f.Excerpt, "…(")
		revealed += utf8.RuneCountInString(prefix)
	}
	if revealed > 4 {
		t.Errorf("one private key: %d flags reveal %d characters of it, want at most 4", len(flags), revealed)
	}
}

// Suppressing a key's body ends at the first line that is not key material,
// so a header without an END line cannot hide what follows it.
func TestOnePEMKeyStopsAtOtherText(t *testing.T) {
	text := "-----BEGIN RSA " + "PRIVATE KEY-----\n" + strings.Repeat("QUJD", 16) + "\n\nthe deploy user has AKIA" + "QZ7X" + strings.Repeat("A1B2", 3) + "\n"
	if got := ruleIDs(Scan(text)); !slices.Equal(got, []string{"private-key", "aws-access-key"}) {
		t.Errorf("rules = %v, want [private-key aws-access-key]", got)
	}
}
