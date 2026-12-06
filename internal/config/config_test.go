// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseValid(t *testing.T) {
	tests := []struct {
		name string
		doc  string
		want func(c *Config)
	}{
		{name: "empty document gives defaults", doc: "", want: func(*Config) {}},
		{
			name: "every key set",
			doc: `[server]
listen = ["192.0.2.10:8000", "[2001:db8::1]:8443", ":9000", "stream.example.com:80"]
shutdown_timeout = "30s"
read_header_timeout = "2500ms"
max_header_bytes = 4096

[log]
level = "debug"
format = "json"
`,
			want: func(c *Config) {
				c.Server.Listen = []string{"192.0.2.10:8000", "[2001:db8::1]:8443", ":9000", "stream.example.com:80"}
				c.Server.ShutdownTimeout = Duration(30 * time.Second)
				c.Server.ReadHeaderTimeout = Duration(2500 * time.Millisecond)
				c.Server.MaxHeaderBytes = 4096
				c.Log.Level = "debug"
				c.Log.Format = "json"
			},
		},
		{
			name: "dotted keys",
			doc:  "server.shutdown_timeout = \"1m\"\n",
			want: func(c *Config) { c.Server.ShutdownTimeout = Duration(time.Minute) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse("test.toml", []byte(tt.doc))
			if err != nil {
				t.Fatalf("Parse returned an error: %v", err)
			}
			want := Defaults()
			tt.want(&want)
			if !reflect.DeepEqual(*got, want) {
				t.Errorf("Parse = %+v, want %+v", *got, want)
			}
		})
	}
}

func TestParseProblems(t *testing.T) {
	tests := []struct {
		name string
		doc  string
		want []Problem
	}{
		{
			name: "unknown keys are all reported",
			doc:  "[server]\nlistne = [\":8000\"]\nshutdown_timeout = \"5s\"\nmax_header_byte = 1\n",
			want: []Problem{
				{Line: 2, Column: 1, Key: "server.listne", Message: "server.listne is not a known configuration key."},
				{Line: 4, Column: 1, Key: "server.max_header_byte", Message: "server.max_header_byte is not a known configuration key."},
			},
		},
		{
			name: "unknown table",
			doc:  "[mounts]\nname = \"x\"\n",
			want: []Problem{{Line: 1, Column: 2, Key: "mounts", Message: "mounts is not a known configuration key."}},
		},
		{
			name: "wrong type",
			doc:  "[server]\nmax_header_bytes = \"big\"\n",
			want: []Problem{{Line: 2, Column: 1, Key: "server.max_header_bytes", Message: "server.max_header_bytes must be an integer, but the file gives a string."}},
		},
		{
			name: "bad duration",
			doc:  "[server]\nshutdown_timeout = \"ten seconds\"\n",
			want: []Problem{{Line: 2, Column: 1, Key: "server.shutdown_timeout", Message: `server.shutdown_timeout must be a duration string such as "10s", but "ten seconds" is not a duration (write a number followed by a unit, such as "10s" or "500ms").`}},
		},
		{
			name: "syntax error",
			doc:  "[server\n",
			want: []Problem{{Line: 1, Column: 8, Message: "The file is not valid TOML: expected ']' to close table name."}},
		},
		{
			name: "unknown keys, type errors and invalid values are reported together",
			doc:  "[server]\nlistne = 1\nmax_header_bytes = \"x\"\nlisten = [\":8000\", 5]\nshutdown_timeout = \"0s\"\n[server.extra]\na = 1\n[mounts]\n",
			want: []Problem{
				{Line: 2, Column: 1, Key: "server.listne", Message: "server.listne is not a known configuration key."},
				{Line: 3, Column: 1, Key: "server.max_header_bytes", Message: "server.max_header_bytes must be an integer, but the file gives a string."},
				{Line: 4, Column: 1, Key: "server.listen", Message: "server.listen must be a list of strings, but item 2 of the list is an integer."},
				{Line: 5, Column: 1, Key: "server.shutdown_timeout", Message: "server.shutdown_timeout must be greater than zero, but it is 0s."},
				{Line: 6, Column: 2, Key: "server.extra", Message: "server.extra is not a known configuration key."},
				{Line: 8, Column: 2, Key: "mounts", Message: "mounts is not a known configuration key."},
			},
		},
		{
			name: "table given as a value",
			doc:  "server = 5\n",
			want: []Problem{{Line: 1, Column: 1, Key: "server", Message: "server must be a table, but the file gives an integer."}},
		},
		{
			name: "array of tables in place of a table",
			doc:  "[[server]]\nlisten = [\":1\"]\n",
			want: []Problem{{Line: 1, Column: 3, Key: "server", Message: "server must be a table, but the file gives an array."}},
		},
		{
			name: "integer out of range",
			doc:  "[server]\nmax_header_bytes = 9223372036854775807\n",
			want: []Problem{{Line: 2, Column: 1, Key: "server.max_header_bytes", Message: "server.max_header_bytes must be between 1024 and 1048576 bytes, but it is 9223372036854775807."}},
		},
		{
			name: "every validation problem is reported with its position",
			doc: `[server]
listen = ["192.0.2.1", ":8000", ":8000", ":99999"]
shutdown_timeout = "-1s"
read_header_timeout = "0s"
max_header_bytes = 10
`,
			want: []Problem{
				{Line: 2, Column: 1, Key: "server.listen", Message: `server.listen contains "192.0.2.1", which is not in host:port form (write an IPv6 address in brackets, for example [2001:db8::1]:8000).`},
				{Line: 2, Column: 1, Key: "server.listen", Message: `server.listen contains ":8000" more than once.`},
				{Line: 2, Column: 1, Key: "server.listen", Message: `server.listen contains ":99999", which does not end in a port number between 1 and 65535.`},
				{Line: 3, Column: 1, Key: "server.shutdown_timeout", Message: "server.shutdown_timeout must be greater than zero, but it is -1s."},
				{Line: 4, Column: 1, Key: "server.read_header_timeout", Message: "server.read_header_timeout must be greater than zero, but it is 0s."},
				{Line: 5, Column: 1, Key: "server.max_header_bytes", Message: "server.max_header_bytes must be between 1024 and 1048576 bytes, but it is 10."},
			},
		},
		{
			name: "log settings",
			doc:  "[log]\nlevel = \"verbose\"\nformat = \"xml\"\n",
			want: []Problem{
				{Line: 2, Column: 1, Key: "log.level", Message: `log.level must be one of debug, info, warn or error, but it is "verbose".`},
				{Line: 3, Column: 1, Key: "log.format", Message: `log.format must be text or json, but it is "xml".`},
			},
		},
		{
			name: "empty listen list",
			doc:  "server.listen = []\n",
			want: []Problem{{Line: 1, Column: 1, Key: "server.listen", Message: "server.listen must name at least one address to listen on."}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Parse("test.toml", []byte(tt.doc))
			if cfg != nil {
				t.Errorf("Parse returned a configuration along with problems: %+v", cfg)
			}
			var cerr *Error
			if !errors.As(err, &cerr) {
				t.Fatalf("Parse error = %v (%T), want *Error", err, err)
			}
			for i := range tt.want {
				tt.want[i].File = "test.toml"
			}
			if !reflect.DeepEqual(cerr.Problems, tt.want) {
				t.Errorf("problems:\n got %#v\nwant %#v", cerr.Problems, tt.want)
			}
		})
	}
}

func TestErrorFormatting(t *testing.T) {
	err := &Error{Problems: []Problem{
		{File: "a.toml", Line: 3, Column: 1, Key: "server.x", Message: "server.x is not a known configuration key."},
		{File: "a.toml", Message: "Something without a position."},
	}}
	want := "the configuration has 2 problems:\na.toml:3:1: server.x is not a known configuration key.\na.toml: Something without a position."
	if got := err.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	one := &Error{Problems: err.Problems[:1]}
	if got := one.Error(); !strings.HasPrefix(got, "the configuration has 1 problem:\n") {
		t.Errorf("Error() = %q, want a singular summary", got)
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()

	good := filepath.Join(dir, "good.toml")
	if err := os.WriteFile(good, []byte("[server]\nlisten = [\":8001\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(good)
	if err != nil {
		t.Fatalf("Load(%s) returned an error: %v", good, err)
	}
	if want := []string{":8001"}; !reflect.DeepEqual(cfg.Server.Listen, want) {
		t.Errorf("Listen = %q, want %q", cfg.Server.Listen, want)
	}

	bad := filepath.Join(dir, "bad.toml")
	if err := os.WriteFile(bad, []byte("[server]\nbogus = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Load(bad)
	var cerr *Error
	if !errors.As(err, &cerr) || cerr.Problems[0].File != bad {
		t.Errorf("Load(%s) error = %v, want an *Error naming the file", bad, err)
	}

	if _, err := Load(filepath.Join(dir, "missing.toml")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Load of a missing file returned %v, want an error wrapping os.ErrNotExist", err)
	}

	big := filepath.Join(dir, "big.toml")
	if err := os.WriteFile(big, make([]byte, MaxFileSize+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(big); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("Load of an oversized file returned %v, want a size error", err)
	}
}

func TestKeys(t *testing.T) {
	var got []string
	for _, k := range Keys() {
		got = append(got, k.Path+": "+k.Type+" = "+k.Default)
	}
	want := []string{
		`server.listen: a list of strings = ["0.0.0.0:8000", "[::]:8000"]`,
		`server.shutdown_timeout: a duration string such as "10s" = "10s"`,
		`server.read_header_timeout: a duration string such as "10s" = "10s"`,
		"server.max_header_bytes: an integer = 16384",
		`log.level: a string = "info"`,
		`log.format: a string = "text"`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Keys() =\n%q\nwant\n%q", got, want)
	}
}

func TestDefaultsAreValid(t *testing.T) {
	cfg := Defaults()
	if problems := validate(&cfg); len(problems) > 0 {
		t.Errorf("Defaults() fails validation: %+v", problems)
	}
}

func TestLogSettings(t *testing.T) {
	for level, want := range map[string]slog.Level{"debug": slog.LevelDebug, "info": slog.LevelInfo, "warn": slog.LevelWarn, "error": slog.LevelError} {
		if got := (Log{Level: level}).SlogLevel(); got != want {
			t.Errorf("SlogLevel for %q = %v, want %v", level, got, want)
		}
	}
	if !(Log{Format: "json"}).JSON() || (Log{Format: "text"}).JSON() {
		t.Error("JSON() does not follow Format")
	}
}
