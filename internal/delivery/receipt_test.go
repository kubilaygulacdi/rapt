package delivery

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/identity"
)

// TestAck: a receipt holds the record rapt_read read under, as it was:
// the same seq, bytes and time, and my handle. A record made again since
// (the document given again) is stale, and a receipt of an earlier record,
// of other bytes or of another person does not count.
func TestAck(t *testing.T) {
	sumA := strings.Repeat("a", 64)
	data := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &flow.Flow{Data: data, Log: audit.New(filepath.Join(data, "audit.jsonl")), Me: identity.Identity{Handle: "bora"}}
	given := time.Date(2026, 12, 21, 10, 0, 0, 123, time.UTC)
	r := Record{Thread: "T-7f3k9q", Seq: 2, Path: "threads/2026/T-7f3k9q/002-document.v1.md", SHA256: sumA, Delivered: given}
	if err := Ack(f, r, given.Add(time.Minute)); err == nil {
		t.Fatal("Ack with no record made a receipt")
	}
	if err := Mark(Dir(data), r); err != nil {
		t.Fatal(err)
	}
	if rs, err := Receipts(data, r.Thread); err != nil || Acked(rs, r, "bora") {
		t.Fatalf("before the read: %v %v", rs, err)
	}
	if err := Ack(f, r, given.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	rs, err := Receipts(data, r.Thread)
	if err != nil || !Acked(rs, r, "bora") {
		t.Fatalf("after the read: %v %v", rs, err)
	}
	if st, err := os.Stat(filepath.Join(ReceiptDir(data), "T-7f3k9q-2.json")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("receipt file: %v %v", st, err)
	}
	if es, err := f.Log.Read(); err != nil || len(es) != 1 || es[0].Event != audit.DocumentReadByAgent || es[0].ContentSHA256 != sumA {
		t.Errorf("audit: %+v %v", es, err)
	}
	for name, x := range map[string]Record{
		"given again": {Thread: r.Thread, Seq: 2, Path: r.Path, SHA256: r.SHA256, Delivered: given.Add(time.Hour)},
		"other bytes": {Thread: r.Thread, Seq: 2, Path: r.Path, SHA256: strings.Repeat("c", 64), Delivered: given},
		"other seq":   {Thread: r.Thread, Seq: 3, Path: r.Path, SHA256: r.SHA256, Delivered: given},
	} {
		if Acked(rs, x, "bora") {
			t.Errorf("%s: counted as read", name)
		}
	}
	if Acked(rs, r, "ada") {
		t.Error("another person's receipt counted")
	}
	// Given again while the agent read: the old record is stale.
	again := r
	again.Delivered = given.Add(time.Hour)
	if err := Mark(Dir(data), again); err != nil {
		t.Fatal(err)
	}
	if err := Ack(f, r, given.Add(2*time.Hour)); !errors.Is(err, ErrStale) {
		t.Errorf("Ack under a replaced record: %v, want ErrStale", err)
	}
	if rs, _ := Receipts(data, r.Thread); Acked(rs, again, "bora") {
		t.Error("the new record counts as read")
	}
}
