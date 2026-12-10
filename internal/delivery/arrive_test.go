package delivery

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// TestArriveHolds: Arrive holds for its human an answer the scanner flags,
// and one whose text holds characters a terminal does not show (a client
// other than rapt can sign such bytes), before it looks at the hub.
func TestArriveHolds(t *testing.T) {
	open := func() (*flow.Flow, error) { t.Fatal("Arrive went on to deliver"); return nil, nil }
	for name, c := range map[string]struct{ body, want string }{
		"a secret":      {"## Answers\n\n    api_key = \"Zx9Qw3Er7Ty1Ui5Op2AsDf\"\n", "the scanner flagged"},
		"bidi controls": {"## Answers\n\n**A1.** [answered] Safe ‮to send\n", "characters a terminal does not show"},
		"tag letters":   {"## Answers\n\n**A1.** [answered] Yes.\U000E0049\U000E0067\U000E006E\n", "characters a terminal does not show"},
	} {
		raw := []byte(c.body)
		sum := sha256.Sum256(raw)
		a := flow.Msg{Path: "threads/2026/T-7f3k9q/002-answer.v1.md", Sum: hex.EncodeToString(sum[:]), Msg: message.Message{Thread: "T-7f3k9q", Seq: 2}}
		if err := Arrive(open, a, raw, time.Now(), func() error { return nil }); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}
