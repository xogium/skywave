// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"reflect"
	"testing"
	"time"
)

func TestKeyLeftOut(t *testing.T) {
	cfg := Defaults()
	cfg.MountDefaults.MaxListeners = 7
	cfg.Server.MaxListeners = 3 // Set in the file, so not what leaving it out gives.
	want := map[string]struct {
		kind  Kind
		value any
	}{
		"server.max_listeners":         {KindInt, Defaults().Server.MaxListeners},
		"mount.max_listeners":          {KindInt, 7},
		"mount_defaults.max_listeners": {KindInt, Defaults().MountDefaults.MaxListeners},
		"mount.path":                   {KindString, ""},
		"server.srt.latency":           {KindDuration, Duration(120 * time.Millisecond)},
		"server.listen":                {KindList, Defaults().Server.Listen},
		"server.listener.tls":          {KindBool, false},
		"event_webhook.headers":        {KindTable, map[string]string(nil)},
	}
	for _, k := range Keys() {
		w, ok := want[k.Path]
		if !ok {
			continue
		}
		delete(want, k.Path)
		if got := k.LeftOut(&cfg); k.Kind != w.kind || !reflect.DeepEqual(got, w.value) {
			t.Errorf("%s: kind %d, left out %#v; want %d, %#v", k.Path, k.Kind, got, w.kind, w.value)
		}
	}
	if len(want) > 0 {
		t.Errorf("no such keys: %v", want)
	}
}
