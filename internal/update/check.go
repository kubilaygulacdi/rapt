package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// CheckFile is the daily check's cache in rapt's data directory.
const CheckFile = "update.json"

// checkEvery is how often a newer release is looked for, and checkFor how
// long a look may take.
const (
	checkEvery = 24 * time.Hour
	checkFor   = 5 * time.Second
)

// Check is the daily look for a newer release than Current, behind the
// notice in 'rapt ui' and 'rapt setup'. It asks Base for its latest
// release at most once a day, and nothing else, keeping the answer in
// File (0600, its folder 0700).
type Check struct {
	File, Base, Current string
	Client              *http.Client     // nil: http.DefaultClient
	Now                 func() time.Time // nil: time.Now
}

// cache is File's content.
type cache struct {
	Checked time.Time `json:"checked"`
	Base    string    `json:"base"`
	Latest  string    `json:"latest,omitempty"`
}

// NewCheck is the check for this rapt, current, with data, rapt's data
// directory: nil when there is none to make, as with
// RAPT_NO_UPDATE_CHECK=1, a dev build, or a RAPT_DOWNLOAD_BASE rapt
// doesn't take.
func NewCheck(getenv func(string) string, data, current string) *Check {
	if getenv("RAPT_NO_UPDATE_CHECK") == "1" || !IsRelease(current) || data == "" {
		return nil
	}
	base, err := Base(getenv)
	if err != nil {
		return nil
	}
	return &Check{File: filepath.Join(data, CheckFile), Base: base, Current: current}
}

// Notice is the line that says a newer release is out, "" if none is or
// the check failed: it asks Base only when the cache is a day old, or of
// another base.
func (c *Check) Notice(ctx context.Context) string {
	if c == nil {
		return ""
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	t := now()
	old, _ := c.read()
	latest := ""
	if old.Base == c.Base {
		latest = old.Latest
	}
	if old.Base != c.Base || t.Sub(old.Checked) >= checkEvery || old.Checked.After(t.Add(time.Hour)) {
		client := c.Client
		if client == nil {
			client = http.DefaultClient
		}
		ctx, cancel := context.WithTimeout(ctx, checkFor)
		tag, err := Latest(ctx, client, c.Base)
		cancel()
		if err == nil {
			latest = tag
		}
		// A failed check waits a day too; it says nothing.
		c.write(cache{Checked: t, Base: c.Base, Latest: latest})
	}
	return NoticeFor(c.Current, latest)
}

// NoticeFor is the notice for latest, "" unless it is newer than current.
func NoticeFor(current, latest string) string {
	if !Newer(latest, current) {
		return ""
	}
	return "rapt " + latest + " is out: run 'rapt update'"
}

func (c *Check) read() (cache, error) {
	var k cache
	f, err := os.OpenFile(c.File, os.O_RDONLY|safefs.NoFollow, 0)
	if err != nil {
		return k, err
	}
	defer f.Close()
	err = json.NewDecoder(f).Decode(&k)
	if !IsRelease(k.Latest) {
		k.Latest = ""
	}
	return k, err
}

// write replaces File with k, quietly: a check that can't keep its answer
// asks again next time.
func (c *Check) write(k cache) {
	b, _ := json.Marshal(k)
	dir := filepath.Dir(c.File)
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	f, err := os.CreateTemp(dir, ".update-*") // 0600
	if err != nil {
		return
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), c.File)
	}
	if err != nil {
		os.Remove(f.Name())
	}
}
