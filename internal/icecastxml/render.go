// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastxml

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/xogium/skywave/internal/config"
)

// render writes the configuration as TOML.
//
// Icecast gives a mount with a <mount> block of its own the global
// settings, and only mounts without one the settings of
// <mount type="default">; Skywave gives [mount_defaults] to both. So
// [mount_defaults] gets the default mount's settings, and each [[mount]]
// whose block leaves one of them out gets the global value back.
func (c *converter) render() []byte {
	var b strings.Builder
	comment(&b, fmt.Sprintf("Converted from %s by skywave import-icecast. Read the notes below, then check the file with skywave check before using it.", c.opt.Name))
	c.server.write(&b)
	for _, t := range c.listeners {
		t.write(&b)
	}
	c.log.write(&b)
	c.admin.write(&b)

	defaults := table{header: "[mount_defaults]", notes: slices.Concat(c.base.notes, c.dynamic.notes)}
	for _, kv := range c.base.keys {
		defaults.set(kv.key, kv.val)
	}
	for _, kv := range c.dynamic.keys {
		defaults.set(kv.key, kv.val)
	}
	defaults.write(&b)

	for _, m := range c.mounts {
		t := table{header: "[[mount]]", notes: m.settings.notes, keys: slices.Clone(m.own.keys)}
		for _, kv := range m.settings.keys {
			t.set(kv.key, kv.val)
		}
		for _, kv := range c.dynamic.keys {
			if _, set := m.settings.get(kv.key); set {
				continue
			}
			global, ok := c.base.get(kv.key)
			if !ok {
				global, ok = skywaveDefault(kv.key)
			}
			if ok && !reflect.DeepEqual(global, kv.val) {
				t.set(kv.key, global)
			}
		}
		t.write(&b)
	}
	for _, t := range c.tls {
		t.write(&b)
	}
	return []byte(b.String())
}

// skywaveDefault returns Skywave's default value of a mount setting the
// converter writes, when it has one.
func skywaveDefault(key string) (any, bool) {
	d := config.DefaultMountSettings()
	switch key {
	case "source_user":
		return d.SourceUser, true
	case "max_listeners":
		return d.MaxListeners, true
	case "burst_size":
		return d.BurstSize, true
	case "icy_metaint":
		return d.IcyMetaint, true
	case "public_page":
		return d.PublicPage, true
	case "listener_users_file":
		return d.ListenerUsersFile, true
	case "listener_webhook_url":
		return d.ListenerWebhookURL, true
	}
	return nil, false
}

// check validates out as Skywave would, warns about each problem, and
// reports whether there was none.
func (c *converter) check(out []byte) bool {
	_, err := config.Parse("the converted configuration", out)
	var cerr *config.Error
	switch {
	case err == nil:
		return true
	case errors.As(err, &cerr):
		for _, p := range cerr.Problems {
			c.warnings = append(c.warnings, Warning{Text: fmt.Sprintf("The converted configuration needs a change before Skywave accepts it: %s", p.Message)})
		}
	default:
		c.warnings = append(c.warnings, Warning{Text: fmt.Sprintf("The converted configuration could not be checked: %v.", err)})
	}
	return false
}

// sortWarnings orders ws by line, those without a line last, keeping
// the order of warnings on the same line.
func sortWarnings(ws []Warning) {
	slices.SortStableFunc(ws, func(a, b Warning) int {
		switch {
		case a.Line == b.Line:
			return 0
		case a.Line == 0:
			return 1
		case b.Line == 0:
			return -1
		}
		return a.Line - b.Line
	})
}
