package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// CheckFile is the check's cache in rapt's data directory.
const CheckFile = "update.json"

// checkEvery is how often Newer looks for a newer release.
const checkEvery = 24 * time.Hour

// Check is the look for a newer release than Current. It asks Base for its
// latest release, and nothing else, keeping the answer in File (0600, its
// folder 0700): at each opening of the workspace (Ask), and at most once a
// day for 'rapt setup' and 'rapt mcp' (Newer).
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
	Told    string    `json:"told,omitempty"` // Tell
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

// Notice is the line that says a newer release is out (Newer), "" if none
// is.
func (c *Check) Notice(ctx context.Context) string {
	if c == nil {
		return ""
	}
	return NoticeFor(c.Current, c.Newer(ctx))
}

// Newer is the latest release if it is newer than Current, else "", also
// when the check failed: it asks Base only when the cache is a day old, or
// of another base.
func (c *Check) Newer(ctx context.Context) string {
	t := c.now()
	if old, _ := c.read(); old.Base != c.Base || t.Sub(old.Checked) >= checkEvery || old.Checked.After(t.Add(time.Hour)) {
		latest, _ := c.Ask(ctx) // a failed check says nothing
		return latest
	}
	return c.Known()
}

// Known is the latest release the cache holds for Base if it is newer than
// Current, else "". It asks nothing.
func (c *Check) Known() string {
	k, _ := c.read()
	return c.newer(k)
}

func (c *Check) newer(k cache) string {
	if k.Base == c.Base && Newer(k.Latest, c.Current) {
		return k.Latest
	}
	return ""
}

// Told reports whether Tell was called for latest.
func (c *Check) Told(latest string) bool {
	k, _ := c.read()
	return k.Told == latest
}

// Tell keeps that the person was told this rapt can't be updated in place
// to latest: once is enough.
func (c *Check) Tell(latest string) {
	k, _ := c.read()
	k.Told = latest
	c.write(k)
}

// Ask asks Base for its latest release now (Latest), and keeps the answer
// for Known; latest is as Known's. A failed check keeps the last answer,
// and makes Newer wait a day too; one that ctx ended is none.
func (c *Check) Ask(ctx context.Context) (latest string, err error) {
	client := c.Client
	if client == nil {
		client = http.DefaultClient
	}
	t := c.now()
	tag, err := Latest(ctx, client, c.Base)
	old, _ := c.read()
	k := cache{Checked: t, Base: c.Base, Latest: tag, Told: old.Told}
	if err != nil && old.Base == c.Base {
		k.Latest = old.Latest
	}
	if ctx.Err() == nil {
		c.write(k)
	}
	return c.newer(k), err
}

func (c *Check) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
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
	// Opening the workspace waits for this read: a FIFO must not hold it.
	f, err := os.OpenFile(c.File, os.O_RDONLY|safefs.NoFollow|syscall.O_NONBLOCK, 0)
	if err != nil {
		return k, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return k, errors.New("not a regular file")
	}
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
