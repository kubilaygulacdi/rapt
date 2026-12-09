// Package releasetest is a fake release server for tests of 'rapt
// update': GitHub Releases' layout, over TLS, with archives as goreleaser
// makes them and their checksums.txt. It never touches the network.
package releasetest

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// Server serves one release, Tag, as base/latest (a redirect to
// base/tag/<Tag>) and base/download/<Tag>/<file>.
type Server struct {
	*httptest.Server
	Tag   string
	Files map[string][]byte // by name, checksums.txt included; tests may change them
	Hits  atomic.Int32      // requests for base/latest
}

// New serves tag with the binary bin in each archive of goos/goarch (as
// "linux/amd64"), with checksums.txt listing them all.
func New(t *testing.T, tag string, bin []byte, targets ...string) *Server {
	t.Helper()
	s := &Server{Tag: tag, Files: map[string][]byte{}}
	var sums strings.Builder
	for _, tg := range targets {
		goos, goarch, _ := strings.Cut(tg, "/")
		var name string
		var b []byte
		if goos == "windows" {
			name, b = "rapt_"+goos+"_"+goarch+".zip", Zip(t, map[string][]byte{"LICENSE": []byte("license"), "rapt.exe": bin})
		} else {
			name, b = "rapt_"+goos+"_"+goarch+".tar.gz", TarGz(t, map[string][]byte{"LICENSE": []byte("license"), "rapt": bin})
		}
		s.Files[name] = b
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(b), name)
	}
	s.Files["checksums.txt"] = []byte(sums.String())
	s.Server = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	switch p := r.URL.Path; {
	case p == "/latest":
		s.Hits.Add(1)
		http.Redirect(w, r, "/tag/"+s.Tag, http.StatusFound)
	case strings.HasPrefix(p, "/download/"+s.Tag+"/"):
		b, ok := s.Files[strings.TrimPrefix(p, "/download/"+s.Tag+"/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	default:
		http.NotFound(w, r)
	}
}

// TarGz is a tar.gz archive of files, mode 0755.
func TarGz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for name, b := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Zip is a zip archive of files.
func Zip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, b := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
