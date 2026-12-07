package integration

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Plan is a change to files on this machine, made in steps: Text says it,
// and what, in a few words each, the parts of rapt's install it changes.
type Plan struct {
	Text   string
	Notice string // a line for the person beside the change, "" for none: Unboxed
	steps  []func(context.Context) error
	what   []string
}

// Empty reports a plan that changes nothing.
func (p Plan) Empty() bool { return len(p.steps) == 0 }

// Changes is what the plan changes of rapt's install, as one line: "its
// rules in Claude Code's settings, its /rapt skill and its MCP server";
// "its files" when it changes none of those three (an exclude file, a
// directory).
func (p Plan) Changes() string {
	switch n := len(p.what); n {
	case 0:
		return "its files"
	case 1:
		return p.what[0]
	default:
		return strings.Join(p.what[:n-1], ", ") + " and " + p.what[n-1]
	}
}

// changes notes that the plan changes w, once.
func (p *Plan) changes(w string) {
	if !slices.Contains(p.what, w) {
		p.what = append(p.what, w)
	}
}

// Apply makes p's changes, in order.
func (p Plan) Apply(ctx context.Context) error {
	for _, s := range p.steps {
		if err := s(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (p *Plan) step(text string, s func(context.Context) error) {
	p.Text += text + "\n"
	p.steps = append(p.steps, s)
}

// object is a JSON object that keeps its keys' order and the bytes of its
// values, so a settings file rapt merges into changes only where rapt
// changes it.
type object struct {
	keys []string
	vals map[string]json.RawMessage
}

// parse reads a JSON object; blank input is an empty one. Anything else,
// a key twice included, is an error.
func parse(b []byte) (*object, error) {
	o := &object{vals: map[string]json.RawMessage{}}
	if len(bytes.TrimSpace(b)) == 0 {
		return o, nil
	}
	d := json.NewDecoder(bytes.NewReader(b))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("it is not a JSON object")
	}
	for d.More() {
		t, err := d.Token()
		var v json.RawMessage
		if err == nil {
			err = d.Decode(&v)
		}
		k, _ := t.(string)
		if _, dup := o.vals[k]; err == nil && dup {
			err = fmt.Errorf("key %q is there twice", k)
		}
		if err != nil {
			return nil, err
		}
		o.keys, o.vals[k] = append(o.keys, k), v
	}
	if _, err := d.Token(); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("there is more after the JSON object")
	}
	return o, unique(b)
}

// unique refuses a key twice in any object of b, valid JSON: Claude Code's
// JSON.parse would take the last value, and rapt would read another.
func unique(b []byte) error {
	type frame struct {
		keys map[string]bool // nil in an array
		key  bool            // the next token is a key
	}
	var st []*frame
	done := func() { // a value ended
		if n := len(st); n > 0 && st[n-1].keys != nil {
			st[n-1].key = true
		}
	}
	d := json.NewDecoder(bytes.NewReader(b))
	for {
		t, err := d.Token()
		if err != nil {
			return ignoreEOF(err)
		}
		switch top := len(st) - 1; {
		case t == json.Delim('}') || t == json.Delim(']'):
			st = st[:top]
			done()
		case top >= 0 && st[top].key:
			k, _ := t.(string)
			if st[top].keys[k] {
				return fmt.Errorf("key %q is there twice", k)
			}
			st[top].keys[k], st[top].key = true, false
		case t == json.Delim('{'):
			st = append(st, &frame{keys: map[string]bool{}, key: true})
		case t == json.Delim('['):
			st = append(st, &frame{})
		default:
			done()
		}
	}
}

func ignoreEOF(err error) error {
	if err == io.EOF {
		return nil
	}
	return err
}

func (o *object) raw() json.RawMessage {
	b := []byte{'{'}
	for i, k := range o.keys {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(append(append(b, marshal(k)...), ':'), o.vals[k]...)
	}
	return append(b, '}')
}

// set sets k to v, at the end if k is new; nil deletes k.
func (o *object) set(k string, v json.RawMessage) {
	if v == nil {
		o.keys = slices.DeleteFunc(o.keys, func(x string) bool { return x == k })
		delete(o.vals, k)
		return
	}
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
}

// edit sets the value at path, dotted, to what fn returns for the value
// there (nil if none), making objects on the way. nil deletes it, and an
// object it leaves empty goes too.
func edit(o *object, path string, fn func(json.RawMessage) (json.RawMessage, error)) error {
	k, rest, nested := strings.Cut(path, ".")
	if !nested {
		v, err := fn(o.vals[k])
		if err == nil {
			o.set(k, v)
		}
		return err
	}
	child, err := parse(o.vals[k])
	if err == nil {
		err = edit(child, rest, fn)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", k, err)
	}
	if len(child.keys) == 0 {
		o.set(k, nil)
	} else {
		o.set(k, child.raw())
	}
	return nil
}

// lookup is the value at path, dotted, or nil.
func lookup(o *object, path string) json.RawMessage {
	k, rest, nested := strings.Cut(path, ".")
	if !nested {
		return o.vals[k]
	}
	child, err := parse(o.vals[k])
	if err != nil {
		return nil
	}
	return lookup(child, rest)
}

// strs reads a list of strings; nil is an empty one.
func strs(raw json.RawMessage) ([]string, error) {
	var l []string
	if raw != nil && json.Unmarshal(raw, &l) != nil {
		return nil, errors.New("it is not a list of strings")
	}
	return l, nil
}

// marshal is v's JSON, with <, > and & as they are.
func marshal(v any) json.RawMessage {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.Encode(v) // strings, lists of them and booleans: it can't fail
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

// format lays o out as like, the file it came from, is indented.
func format(o *object, like []byte) []byte {
	indent := "  "
	if _, rest, ok := bytes.Cut(like, []byte("\n")); ok {
		if ws := rest[:len(rest)-len(bytes.TrimLeft(rest, " \t"))]; len(ws) > 0 {
			indent = string(ws)
		}
	}
	var b bytes.Buffer
	json.Indent(&b, o.raw(), "", indent) // o.raw() is valid JSON
	return append(b.Bytes(), '\n')
}

// diff shows b against a, line by line: "- " a line only a has, "+ " one
// only b has, "  " one both have, with at most 3 unchanged lines around a
// change.
func diff(a, b []byte) string {
	x, y := lines(a), lines(b)
	var ops []string
	if len(x)*len(y) > 1<<22 { // too long to compare: all out, all in
		for _, l := range x {
			ops = append(ops, "- "+l)
		}
		for _, l := range y {
			ops = append(ops, "+ "+l)
		}
	} else {
		lcs := make([][]int, len(x)+1) // lcs[i][j]: the longest common subsequence of x[i:] and y[j:]
		for i := range lcs {
			lcs[i] = make([]int, len(y)+1)
		}
		for i := len(x) - 1; i >= 0; i-- {
			for j := len(y) - 1; j >= 0; j-- {
				if x[i] == y[j] {
					lcs[i][j] = lcs[i+1][j+1] + 1
				} else {
					lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
				}
			}
		}
		for i, j := 0, 0; i < len(x) || j < len(y); {
			switch {
			case i < len(x) && j < len(y) && x[i] == y[j]:
				ops, i, j = append(ops, "  "+x[i]), i+1, j+1
			case i < len(x) && (j == len(y) || lcs[i+1][j] >= lcs[i][j+1]):
				ops, i = append(ops, "- "+x[i]), i+1
			default:
				ops, j = append(ops, "+ "+y[j]), j+1
			}
		}
	}
	var out strings.Builder
	cut := false
	for i, op := range ops {
		if slices.ContainsFunc(ops[max(0, i-3):min(len(ops), i+4)], func(o string) bool { return o[0] != ' ' }) {
			out.WriteString(op + "\n")
			cut = false
		} else if !cut {
			out.WriteString("  …\n")
			cut = true
		}
	}
	return out.String()
}

func lines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// ignore is err, nil if it says a file does not exist.
func ignore(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// backup keeps old, file's bytes when the plan was made, at bak (0600, in
// a 0700 directory), then writes neu over file (over what a symlink names,
// in its mode). If file changed since, it writes nothing.
func backup(file, bak string, old, neu []byte) error {
	target := file
	if t, err := filepath.EvalSymlinks(file); err == nil {
		target = t
	}
	now, err := os.ReadFile(target)
	if err = ignore(err); err == nil && !bytes.Equal(now, old) {
		err = errors.New("it changed since rapt read it; run the command again")
	}
	mode := fs.FileMode(0o600)
	if st, serr := os.Stat(target); err == nil && serr == nil {
		mode = st.Mode().Perm()
		err = write(bak, old, 0o600)
	}
	if err == nil {
		err = write(target, neu, mode)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", file, err)
	}
	return nil
}

// write replaces path with b, through a file renamed into place, making
// its directory 0700 if missing.
func write(path string, b []byte, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".rapt-*")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = cmp.Or(err, f.Chmod(mode), f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}
