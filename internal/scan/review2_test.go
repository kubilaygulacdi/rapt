package scan

// Regression tests from the second review of PR #13: each failed on fix
// commit 32ef92c. Fixtures are built from parts at run time; none is a
// credential.

import (
	"crypto/sha256"
	"encoding/base64"
	"slices"
	"strings"
	"testing"
)

var (
	zz2AWS    = "AKIA" + "QZ7X" + strings.Repeat("A1B2", 3)
	zz2GHP    = "gh" + "p_" + strings.Repeat("aB3dE9", 6)
	zz2Email  = "jane.doe" + "@" + "corp-mail.io"
	zz2Tok20  = "Ab3dE9fGh1" + "JkL2mN0pQr"
	zz2PEMHdr = "-----BEGIN OPENSSH " + "PRIVATE KEY-----"
)

func zz2Rules(fs []Flag) map[string]bool {
	m := map[string]bool{}
	for _, f := range fs {
		m[f.Rule] = true
	}
	return m
}

// R2-1. After a private-key header, Scan skips whole lines that look like
// key material (Comment:/Version: lines, blank lines, bare tokens) instead of
// only suppressing high-entropy on them, so every other rule goes blind.
func TestZZReview2PEMSuppressionHidesOtherRules(t *testing.T) {
	for name, c := range map[string]struct {
		text string
		want []string
	}{
		"Comment line":     {zz2PEMHdr + "\nComment: " + zz2GHP + " " + zz2Email, []string{"github-token", "email"}},
		"Version line":     {zz2PEMHdr + "\nVersion: " + zz2GHP, []string{"github-token"}},
		"blank + bare key": {zz2PEMHdr + "\n\n" + zz2AWS, []string{"aws-access-key"}},
		"header in prose":  {"Never paste a " + zz2PEMHdr + " block.\n\n" + zz2AWS, []string{"aws-access-key"}},
	} {
		got := zz2Rules(Scan(c.text))
		for _, r := range c.want {
			if !got[r] {
				t.Errorf("%s: no %s flag in %q (got %v)", name, r, c.text, got)
			}
		}
	}
}

// R2-2. publicIDs excuses any token that starts with a Stripe object prefix,
// so other vendors' keys with the same prefix (Resend-style re_…_… keys) and
// any random in_/sub_ token pass.
func TestZZReview2StripePrefixExcusesOtherKeys(t *testing.T) {
	for _, text := range []string{
		`const resend = new Resend("re_` + "Pv5dzuF8" + "_" + "LZ6VqwNiNh8hmq6c1yxEU2iw" + `");`,
		"export token in_" + "Ab3dE9fGh1JkL2mN0pQrSt9x",
	} {
		if !hasFlag(Scan(text), "", Secret) {
			t.Errorf("no secret flag in %q", text)
		}
	}
}

// R2-3. Regressions: ODBC/ADO "Pwd=" no longer matches ([_.\-]pwd), and
// unlabelled 20-21 character tokens fall under the new 22-character minimum.
// All of these were flagged on 265942a.
func TestZZReview2Regressions(t *testing.T) {
	for _, text := range []string{
		"Driver={ODBC Driver 18};Server=db;Uid=sa;Pwd=Tr0ub4dor" + "&3x;",
		"UID=root;PWD=Tr0ub4dor" + "&3x;",
		"curl -u ci-bot:" + zz2Tok20 + " https://api.internal.net/2.0/repos",
		"docker login -u bot -p " + zz2Tok20 + " registry.internal.net",
		"the new app password is " + zz2Tok20 + "x",
	} {
		if !hasFlag(Scan(text), "", Secret) {
			t.Errorf("no secret flag in %q", text)
		}
	}
}

// R2-4. The reference test excuses literals: "$" + lower-case/digits or an
// ALL_CAPS word, a dotted value ending in "!", ALL_CAPS_SNAKE, and an
// unquoted value starting with + or /. JSON and single quotes never expand.
func TestZZReview2ReferenceExcusesLiterals(t *testing.T) {
	for _, text := range []string{
		`{"password": "$ecretpassw0rd2024"}`,
		`password: '$UPERSECRET2024'`,
		`{"password": "Acme.Corp.2024!"}`,
		`"api_key": "K7XQ_9ZPM_4RTW_8NBV"`,
		`SESSION_SECRET=+Ab3dE9fGh1JkL2mN`,
	} {
		if !hasFlag(Scan(text), "", Secret) {
			t.Errorf("no secret flag in %q", text)
		}
	}
}

// R2-5. New false positives from the fix commit.
func TestZZReview2NewFalsePositives(t *testing.T) {
	for _, text := range []string{
		`dsn := fmt.Sprintf("%s:%s@tcp(%s:%d)/%s", user, pass, host, port, name)`,
		`"order_id": "01234567890"`,
		`invoice: 00012345678`,
		"This adds basic HTTP/2-based-streaming support.",
		"Use a bearer JWT-based-session-token.",
		`bypass: Ab3dE9fGh1`,
		`secret = config.get("secret_key", fallback=None)`,
		"echo $T | docker login --password-stdin ghcr.io/acme",
	} {
		if got := Scan(text); len(got) > 0 {
			t.Errorf("Scan(%q) = %+v, want no flags", text, got)
		}
	}
}

// Each reference narrowing on its own, where the JSON rule cannot cover for
// a regression in another one.
func TestReferenceNarrowingOneByOne(t *testing.T) {
	for _, text := range []string{
		`password: "$ecretpassw0rd2024"`,    // $ and lower case is not $UPPER_SNAKE
		`password = "Acme.Corp.2024!"`,      // the dotted ! form needs identifier segments
		`api_key = "K7XQ_9ZPM_4RTW_8NBV"`,   // ALL_CAPS_SNAKE needs word segments
		`{"password": "$DB_PASSWORD_PROD"}`, // a JSON string never expands $X
	} {
		if !hasFlag(Scan(text), "", Secret) {
			t.Errorf("no secret flag in %q", text)
		}
	}
	if got := Scan(`"phone_id": "01234567890"`); len(got) > 0 {
		t.Errorf("a *_id key is no phone context: got %+v", got)
	}
}

// Inside a key block only base64 lines lose their high-entropy flags; an
// armor header line keeps every flag.
func TestPEMHeaderLinesKeepHighEntropy(t *testing.T) {
	digest := sha256.Sum256([]byte("poke scanner fixture"))
	text := zz2PEMHdr + "\nComment: " + base64.RawStdEncoding.EncodeToString(digest[:]) + "\n"
	if got := ruleIDs(Scan(text)); !slices.Equal(got, []string{"private-key", "high-entropy"}) {
		t.Errorf("rules = %v, want [private-key high-entropy]", got)
	}
}
