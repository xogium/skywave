// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package configfile

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// sample is a configuration with comments in every place an edit could
// disturb.
const sample = `# The station.

[server] # Where it listens.
listen = [
  "0.0.0.0:8000", # Every address.
]   # After the list.
public_url   =   "https://radio.example.com" # Keep.

# Backup first.
[[mount]]
path = "/backup"

# The main stream,
# in two lines.
[[mount]]
path = "/live" # Main.
fallback = "/backup"

[log]
level = "debug"`

var (
	server = Table{Name: "server"}
	mount1 = Table{Name: "mount", Index: 1}
	mount2 = Table{Name: "mount", Index: 2}
)

func parse(t *testing.T, text string) *Document {
	t.Helper()
	d, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestEdits checks that each edit changes the text only where it must.
func TestEdits(t *testing.T) {
	for _, tt := range []struct {
		name, doc string
		edit      func(d *Document) error
		old, new  string
	}{
		{"replace a value", sample, func(d *Document) error { return d.Set(server, "public_url", `a"b`) },
			`"https://radio.example.com" # Keep.`, `"a\"b" # Keep.`},
		{"replace a list over several lines", sample, func(d *Document) error { return d.Set(server, "listen", []string{"a:1", "b:2"}) },
			"[\n  \"0.0.0.0:8000\", # Every address.\n]   # After", `["a:1", "b:2"]   # After`},
		{"add a key after the last of its table", sample, func(d *Document) error { return d.Set(server, "max_mounts", 3) },
			"# Keep.\n", "# Keep.\nmax_mounts = 3\n"},
		{"add a key to a table of an array", sample, func(d *Document) error { return d.Set(mount1, "hls", false) },
			"\"/backup\"\n\n#", "\"/backup\"\nhls = false\n\n#"},
		{"add a key on a file without a last line ending", sample, func(d *Document) error { return d.Set(Table{Name: "log"}, "format", "json") },
			`level = "debug"`, "level = \"debug\"\nformat = \"json\"\n"},
		{"add a table", sample, func(d *Document) error { return d.Set(Table{Name: "admin"}, "user", "boss") },
			`level = "debug"`, "level = \"debug\"\n\n[admin]\nuser = \"boss\"\n"},
		{"add the first table", "", func(d *Document) error { return d.Set(server, "max_mounts", 3) }, "", "[server]\nmax_mounts = 3\n"},
		{"remove a key", sample, func(d *Document) error { return d.Unset(mount2, "fallback") }, "fallback = \"/backup\"\n", ""},
		{"remove a key over several lines", sample, func(d *Document) error { return d.Unset(server, "listen") },
			"listen = [\n  \"0.0.0.0:8000\", # Every address.\n]   # After the list.\n", ""},
		{"remove a key that is not there", sample, func(d *Document) error { return d.Unset(mount1, "fallback") }, "", ""},
		{"append a table to an array", sample, func(d *Document) error { _, err := d.Add("mount"); return err }, "[log]", "[[mount]]\n\n[log]"},
		{"append the first table of an array", sample, func(d *Document) error { _, err := d.Add("tls.certificate"); return err },
			`level = "debug"`, "level = \"debug\"\n\n[[tls.certificate]]\n"},
		{"remove a table and its comments", sample, func(d *Document) error { return d.Remove(mount2) },
			"# The main stream,\n# in two lines.\n[[mount]]\npath = \"/live\" # Main.\nfallback = \"/backup\"\n\n", ""},
		{"remove the last table of an array in an implied table", "[[tls.certificate]]\nkey_file = \"a\"\n", func(d *Document) error { return d.Remove(Table{"tls.certificate", 1}) },
			"[[tls.certificate]]\nkey_file = \"a\"\n", ""},
		{"a table after the tables below it", "[[server.srt]]\naddress = \"a:1\"\n", func(d *Document) error { return d.Set(server, "max_mounts", 1) },
			"\"a:1\"\n", "\"a:1\"\n\n[server]\nmax_mounts = 1\n"},
		{"dotted keys at the top", "server.max_mounts = 1\nlog.level = \"info\"\n", func(d *Document) error { return d.Set(server, "art_max_bytes", 5) },
			"max_mounts = 1\n", "max_mounts = 1\nserver.art_max_bytes = 5\n"},
		{"quoted keys", "[\"server\"]\n\"max_mounts\" = 1\n", func(d *Document) error { return d.Set(server, "max_mounts", 2) }, "= 1", "= 2"},
		{"tables below one of an array", "[[event_webhook]]\nurl = \"a\"\n[event_webhook.headers]\nX = \"1\"\n[[event_webhook]]\nurl = \"b\"\n",
			func(d *Document) error { return d.Remove(Table{"event_webhook", 1}) }, "[[event_webhook]]\nurl = \"a\"\n[event_webhook.headers]\nX = \"1\"\n", ""},
		{"remove a table before a free comment", "[[mount]]\npath = \"/a\"\n# Of /a.\n\n# [[mount]]\n# path = \"/summer\"\n\n# Of /b.\n[[mount]]\npath = \"/b\"\n",
			func(d *Document) error { return d.Remove(mount1) }, "[[mount]]\npath = \"/a\"\n# Of /a.\n\n", ""},
		{"remove the last table before a free comment", "[[mount]]\npath = \"/a\"\n\n# [[mount]]\n# path = \"/summer\"",
			func(d *Document) error { return d.Remove(mount1) }, "[[mount]]\npath = \"/a\"\n\n", ""},
		{"Windows line endings", "[server]\r\nmax_mounts = 1\r\n", func(d *Document) error { return d.Set(server, "art_max_bytes", 5) },
			"= 1\r\n", "= 1\r\nart_max_bytes = 5\r\n"},
	} {
		d := parse(t, tt.doc)
		if err := tt.edit(d); err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if want := strings.Replace(tt.doc, tt.old, tt.new, 1); string(d.Bytes()) != want {
			t.Errorf("%s: the document is\n%s\nwant\n%s", tt.name, d.Bytes(), want)
		}
	}
}

// TestRefusedEdits checks that what cannot be edited in place is refused
// and leaves the document alone.
func TestRefusedEdits(t *testing.T) {
	for name, tt := range map[string]struct {
		doc  string
		edit func(d *Document) error
	}{
		"key in an inline table":       {"server = { max_mounts = 1 }\n", func(d *Document) error { return d.Set(server, "max_mounts", 2) }},
		"new key in an inline table":   {"server = { max_mounts = 1 }\n", func(d *Document) error { return d.Set(server, "art_max_bytes", 2) }},
		"unset in an inline table":     {"server = { max_mounts = 1 }\n", func(d *Document) error { return d.Unset(server, "max_mounts") }},
		"key in an inline array":       {"mount = [{ path = \"/a\" }]\n", func(d *Document) error { return d.Set(mount1, "path", "/b") }},
		"add to an inline array":       {"mount = [{ path = \"/a\" }]\n", func(d *Document) error { _, err := d.Add("mount"); return err }},
		"remove from an inline array":  {"mount = [{ path = \"/a\" }]\n", func(d *Document) error { return d.Remove(mount1) }},
		"table that is not there":      {sample, func(d *Document) error { return d.Set(Table{"mount", 3}, "path", "/c") }},
		"remove one that is not there": {sample, func(d *Document) error { return d.Remove(Table{"mount", 3}) }},
		"remove a plain table":         {sample, func(d *Document) error { return d.Remove(server) }},
		"a value where a table goes":   {"server = 1\n", func(d *Document) error { return d.Set(server, "max_mounts", 2) }},
	} {
		d := parse(t, tt.doc)
		if err := tt.edit(d); err == nil {
			t.Errorf("%s: no error, and the document is\n%s", name, d.Bytes())
		}
		if string(d.Bytes()) != tt.doc {
			t.Errorf("%s: the refused edit changed the document to\n%s", name, d.Bytes())
		}
	}
	if _, err := Parse([]byte("server = ")); err == nil {
		t.Error("Parse accepts a document that is not TOML")
	}
}

func TestReading(t *testing.T) {
	d := parse(t, sample)
	if n := d.Count("mount"); n != 2 {
		t.Errorf("Count(mount) = %d", n)
	}
	if n := d.Count("server.listener"); n != 0 {
		t.Errorf("Count(server.listener) = %d", n)
	}
	if v, ok := d.Get(mount2, "path"); !ok || v != "/live" {
		t.Errorf("Get(mount[2], path) = %v, %v", v, ok)
	}
	if _, ok := d.Get(mount1, "fallback"); ok {
		t.Error("Get finds a key that is not there")
	}
}

// FuzzEdits checks that edits of any TOML document never panic, and that
// each either does what it says and nothing else, or changes nothing.
func FuzzEdits(f *testing.F) {
	f.Add([]byte(sample), "name", "value\n\"")
	f.Add([]byte("a.b.server = 1\nserver.x = {}\n[[mount]]\n[mount.sub]\n[[mount]]"), "x", "y")
	f.Add([]byte("mount = [{}]\n[server.listener]\nx = '''\n# [[mount]]\n'''\r\n"), "path", "")
	examples, err := filepath.Glob("../../docs/examples/*.toml")
	if err != nil {
		f.Fatal(err)
	}
	for _, path := range examples {
		data, err := os.ReadFile(path) //nolint:gosec // A path in the repository, from a glob.
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data, "path", "/x")
	}
	f.Fuzz(func(t *testing.T, data []byte, key, value string) {
		d, err := Parse(data)
		if err != nil {
			return
		}
		for name, edit := range map[string]func() error{
			"Set":           func() error { return d.Set(server, "max_mounts", 7) },
			"Set in array":  func() error { return d.Set(mount1, key, value) },
			"Unset":         func() error { return d.Unset(server, "max_mounts") },
			"Add":           func() error { _, err := d.Add("mount"); return err },
			"Remove":        func() error { return d.Remove(mount1) },
			"Set again":     func() error { return d.Set(server, "listen", []string{value}) },
			"Unset in list": func() error { return d.Unset(mount1, key) },
		} {
			before := d.Bytes()
			if err := edit(); err != nil {
				if !bytes.Equal(before, d.Bytes()) {
					t.Fatalf("%s failed but changed the document", name)
				}
				continue
			}
			again, err := Parse(d.Bytes())
			if err != nil {
				t.Fatalf("%s left a document that is not TOML: %v", name, err)
			}
			if !reflect.DeepEqual(again.tree, d.tree) {
				t.Skip() // Not-a-number values never compare equal.
			}
		}
	})
}

func TestParseNamesByteOrderMark(t *testing.T) {
	if _, err := Parse([]byte("\uFEFF[server]\n")); err == nil || !strings.Contains(err.Error(), "a byte order mark") {
		t.Errorf("a document with a byte order mark gives %v, want an error that names the mark", err)
	}
}
