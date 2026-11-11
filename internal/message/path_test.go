package message

import (
	"strings"
	"testing"
)

func TestLocation(t *testing.T) {
	ex := examples()
	l := LocationOf(2026, ex[0])
	if got, want := l.Path(), "threads/2026/T-7f3k9q/001-request.v1.md"; got != want {
		t.Errorf("Path = %q, want %q", got, want)
	}
	if got, want := l.SigPath(), "threads/2026/T-7f3k9q/001-request.v1.md.sig"; got != want {
		t.Errorf("SigPath = %q, want %q", got, want)
	}
	big := Location{Year: 2027, Thread: testThread, Seq: 1234, Kind: KindAnswer, Version: 12}
	for _, l := range []Location{l, LocationOf(2026, ex[1]), big} {
		if got, err := ParsePath(l.Path()); err != nil || got != l {
			t.Errorf("ParsePath(%q) = %+v, %v; want %+v", l.Path(), got, err, l)
		}
	}
}

func TestParsePathRejects(t *testing.T) {
	for _, p := range []string{
		"",
		"threads/2026/T-7f3k9q/001-request.v1.md.sig",
		"/threads/2026/T-7f3k9q/001-request.v1.md",
		"hub/threads/2026/T-7f3k9q/001-request.v1.md",
		"threads/26/T-7f3k9q/001-request.v1.md",
		"threads/2026/T-7f3k/001-request.v1.md",
		"threads/2026/../001-request.v1.md",
		"threads/2026/T-7f3k9q/x/001-request.v1.md",
		"threads/2026/T-7f3k9q/1-request.v1.md",
		"threads/2026/T-7f3k9q/0001-request.v1.md",
		"threads/2026/T-7f3k9q/000-request.v1.md",
		"threads/2026/T-7f3k9q/001-question.v1.md",
		"threads/2026/T-7f3k9q/001-request.v0.md",
		"threads/2026/T-7f3k9q/001-request.v01.md",
		"threads/2026/T-7f3k9q/001-request.md",
		"threads/2026/T-7f3k9q/001-request.v1.txt",
		"threads/2026/T-7f3k9q/99999999999999999999-request.v1.md",
	} {
		if l, err := ParsePath(p); err == nil {
			t.Errorf("ParsePath(%q) = %+v, want an error", p, l)
		}
	}
}

func TestParseFile(t *testing.T) {
	data := []byte(readGolden(t, KindAnswer))
	tests := []struct{ name, path, wantErr string }{
		{"matches", "threads/2026/T-7f3k9q/002-answer.v1.md", ""},
		{"other seq", "threads/2026/T-7f3k9q/003-answer.v1.md", "belongs at threads/2026/T-7f3k9q/002-answer.v1.md"},
		{"other kind", "threads/2026/T-7f3k9q/002-note.v1.md", "belongs at"},
		{"other version", "threads/2026/T-7f3k9q/002-answer.v2.md", "belongs at"},
		{"other thread", "threads/2026/T-0000aa/002-answer.v1.md", "belongs at"},
		{"not a message path", "people/bora.json", "is not a message path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := ParseFile(tt.path, data)
			switch {
			case tt.wantErr == "" && (err != nil || m.ID != id(2, 1)):
				t.Errorf("ParseFile = %s, %v", m.ID, err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Errorf("ParseFile error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
	if _, err := ParseFile("threads/2026/T-7f3k9q/002-answer.v1.md", data[:20]); err == nil || !strings.Contains(err.Error(), "002-answer.v1.md: parse message") {
		t.Errorf("ParseFile of a broken file: error = %v", err)
	}
}
