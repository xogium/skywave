// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"strings"
	"testing"
	"testing/synctest"

	"github.com/xogium/skywave/internal/config"
)

// TestPrerollReload checks that a reload changes the file new listeners
// hear, keeps one copy of a file that stays, and warns when the new one
// does not match the stream of the source that is connected.
func TestPrerollReload(t *testing.T) {
	one, two := mp3Path(t, "one.mp3", 1), mp3Path(t, "two.mp3", 100)
	withPreroll := func(path string) config.Mount {
		mc := listed("/live", "")
		mc.PrerollFile, mc.PrerollTitle = path, "Welcome"
		return mc
	}
	synctest.Test(t, func(t *testing.T) {
		reg, logs := fallbackRegistryWith(t, func(mc *config.Mount) { *mc = withPreroll(one) }, [2]string{"/live", ""})
		defaults := testMount("").MountSettings
		m := reg.Lookup("/live")
		src := mp3Source(t, m, stereoKey, 200)
		defer src.Close()
		rd, _, _ := m.Output().Join(0)
		was := m.Preroll(rd)
		if was == nil || was.File.Name != "one.mp3" || was.Metadata.Title() != "Welcome" {
			t.Fatalf("the pre-roll is %+v, want one.mp3", was)
		}
		if m.Postroll(rd) != nil {
			t.Error("a mount without postroll_file has a post-roll")
		}
		// A file used twice, and kept, stays in memory once.
		both := withPreroll(one)
		both.FallbackFile, both.PostrollFile = one, one
		reload(t, reg, defaults, both)
		if got := m.Preroll(rd); got.File != was.File || m.settings.Load().file != was.File {
			t.Error("a reload with the same file keeps a second copy of it")
		}
		// Except as a post-roll, which a listener may hear in one stream
		// with the others.
		post := m.Postroll(rd)
		if post == nil || post.File == was.File {
			t.Errorf("the post-roll is %+v, want a copy of its own", post)
		}
		reload(t, reg, defaults, both)
		if m.Postroll(rd).File != post.File {
			t.Error("a reload with the same post-roll keeps a second copy of it")
		}
		reload(t, reg, defaults, withPreroll(two))
		if got := m.Preroll(rd); got.File.Name != "two.mp3" {
			t.Errorf("after the reload the pre-roll is %s", got.File.Name)
		}
		if strings.Contains(logs.String(), "SW-ROLL-MISMATCH") {
			t.Errorf("a file that matches was warned about:\n%s", logs)
		}
		src.Close()
		synctest.Wait()
		mono := mp3Source(t, m, monoKey, 200)
		defer mono.Close()
		reload(t, reg, defaults, withPreroll(one))
		if !strings.Contains(logs.String(), `id=SW-ROLL-MISMATCH preroll_file=one.mp3 differences="channels 2 instead of 1"`) {
			t.Errorf("a file that does not match was not warned about:\n%s", logs)
		}
		rd, _, _ = m.Output().Join(0)
		if m.Preroll(rd) != nil {
			t.Error("a listener would hear a file that does not match the stream")
		}
		reload(t, reg, defaults, listed("/live", ""))
		if m.Preroll(rd) != nil {
			t.Error("a mount without preroll_file still has a pre-roll")
		}
	})
}
