// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"errors"
	"testing"
)

// FuzzParse checks that Parse never panics and always returns either a
// valid configuration or an *Error with at least one problem.
func FuzzParse(f *testing.F) {
	seeds := []string{
		"",
		"[server]\nlisten = [\":8000\"]\n",
		"[mount_defaults]\nsource_password_hash = \"" + testHash + "\"\n[[mount]]\npath = \"/live\"\nbuffer_size = 65536\n",
		"[server]\nlisten = [\"192.0.2.1:8000\", \"[2001:db8::1]:8000\"]\nshutdown_timeout = \"30s\"\nread_header_timeout = \"5s\"\nmax_header_bytes = 8192\n",
		"server.listen = []\n",
		"[server]\nproxy_protocol_from = [\"192.0.2.0/24\", \"::ffff:192.0.2.0/120\"]\n[[server.listener]]\naddress = \"127.0.0.1:8001\"\nproxy_protocol = true\n",
		"[mount_defaults]\nlistener_allow_from = [\"192.0.2.0/24\"]\n[[mount]]\npath = \"/a\"\nlistener_deny_from = [\"::ffff:192.0.2.1\", \"x\"]\n",
		"[server]\ntrusted_proxies = [\"10.0.0.0/8\", \"2001:db8::1\", \"not an address\"]\n",
		"[server]\nunknown = 1\n[other]\nx = { a = 1, b = [1, 2] }\n",
		"[server]\nmax_header_bytes = \"x\"\n",
		"[server]\nshutdown_timeout = \"-5s\"\n",
		"[[server]]\nlisten = 1\n",
		"[server\n",
		"a = [[[[[[[[1]]]]]]]]\n",
		"\"quoted.key\" = 'x'\nserver.\"listen\" = [':1']\n",
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		cfg, err := Parse("fuzz.toml", data)
		if err != nil {
			var cerr *Error
			if !errors.As(err, &cerr) || len(cerr.Problems) == 0 {
				t.Fatalf("Parse error is %v (%T), want an *Error with problems", err, err)
			}
			if cfg != nil {
				t.Fatal("Parse returned both a configuration and an error")
			}
			_ = cerr.Error()
			return
		}
		if problems := validate(cfg, nil); len(problems) > 0 {
			t.Fatalf("Parse accepted a configuration that fails validation: %+v", problems)
		}
	})
}
