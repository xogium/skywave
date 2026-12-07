// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/stream"
)

// otherHash is a valid hash other than testHash.
const otherHash = "$argon2id$v=19$m=64,t=1,p=1$b3RoZXJzYWx0b3RoZXI$BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc"

// reload prepares and applies a configuration of mounts, with defaults
// as the mount defaults and up to 4 mounts created on the fly.
func reload(t *testing.T, reg *Registry, defaults config.MountSettings, mounts ...config.Mount) Reloaded {
	t.Helper()
	u, err := reg.Prepare(defaults, mounts, 4)
	if err != nil {
		t.Fatal(err)
	}
	return reg.Apply(u)
}

// listed returns a listed mount at path with fallback.
func listed(path, fallback string) config.Mount {
	mc := testMount(path)
	mc.Fallback = fallback
	return mc
}

// untilEnd reads until the listener's stream ends.
func (r *reader) untilEnd() {
	r.t.Helper()
	waitFor(r.t, "the listener's stream to end", func() bool {
		bufs, err := r.rd.Read(nil, 1<<20)
		for _, b := range bufs {
			r.got = append(r.got, b...)
		}
		if errors.Is(err, stream.ErrEnded) {
			return true
		}
		if err != nil {
			r.t.Fatalf("the listener's Read = %v", err)
		}
		return false
	})
}

func TestReloadSettings(t *testing.T) {
	reg, _ := fallbackRegistry(t, [2]string{"/a", ""}, [2]string{"/b", ""})
	a := reg.Lookup("/a")
	hashBefore := a.SourceHash()
	dyn := feed(t, reg.ForSource("/x"), "audio/mpeg", "x")
	defer dyn.Close()

	changedA := listed("/a", "")
	changedA.MaxListeners = 7
	changedA.ListenerDenyFrom = []string{"192.0.2.0/24"}
	defaults := testMount("").MountSettings
	defaults.MaxListeners = 3
	defaults.ListenerAllowFrom = []string{"198.51.100.0/24"}
	defaults.SourcePasswordHash = otherHash
	got := reload(t, reg, defaults, changedA, listed("/c", ""))

	if !slices.Equal(got.Added, []string{"/c"}) || !slices.Equal(got.Removed, []string{"/b"}) || len(got.Kept)+len(got.Listed)+len(got.Fallback) != 0 {
		t.Errorf("Reloaded = %+v", got)
	}
	if reg.Lookup("/a") != a || a.Config().MaxListeners != 7 {
		t.Errorf("/a is a new mount or has max_listeners %d", a.Config().MaxListeners)
	}
	if a.Access().AllowsAddr(netip.MustParseAddr("192.0.2.1")) || !a.Access().AllowsAddr(netip.MustParseAddr("203.0.113.1")) {
		t.Error("/a does not apply its new listener_deny_from")
	}
	if a.SourceHash() != hashBefore {
		t.Error("an unchanged source password hash was parsed again")
	}
	if reg.Lookup("/b") != nil || reg.Lookup("/c") == nil {
		t.Errorf("/b is %v and /c %v after the reload", reg.Lookup("/b"), reg.Lookup("/c"))
	}
	x := reg.Lookup("/x")
	if x == nil || x.Config().MaxListeners != 3 || x.SourceHash() == hashBefore {
		t.Errorf("the mount created on the fly did not take the new defaults: %+v", x)
	}
	if x != nil && (x.Access().AllowsAddr(netip.MustParseAddr("203.0.113.1")) || !x.Access().AllowsAddr(netip.MustParseAddr("198.51.100.1"))) {
		t.Error("the mount created on the fly does not apply the new listener_allow_from")
	}
	if m := reg.ForSource("/y"); m == nil || m.Config().MaxListeners != 3 {
		t.Error("a new mount created on the fly does not use the new defaults")
	}
}

func TestReloadRefused(t *testing.T) {
	reg, _ := fallbackRegistry(t, [2]string{"/a", ""})
	bad := listed("/a", "")
	bad.SourcePasswordHash = "not a hash"
	bad.MaxListeners = 9
	if _, err := reg.Prepare(testMount("").MountSettings, []config.Mount{bad}, 4); err == nil || !strings.Contains(err.Error(), "mount /a") {
		t.Errorf("Prepare = %v, want an error naming mount /a", err)
	}
	if reg.Lookup("/a").Config().MaxListeners == 9 {
		t.Error("a refused reload changed the mount")
	}
}

func TestReloadKeepsAStreamingMount(t *testing.T) {
	reg, _ := fallbackRegistry(t, [2]string{"/a", ""}, [2]string{"/b", ""})
	b := reg.Lookup("/b")
	src := feed(t, b, "audio/mpeg", "b1")
	r := join(t, b, nil)
	r.until("b1", nil)

	got := reload(t, reg, testMount("").MountSettings, listed("/a", ""))
	if !slices.Equal(got.Kept, []string{"/b"}) || len(got.Removed) != 0 {
		t.Errorf("Reloaded = %+v", got)
	}
	if reg.Lookup("/b") != b || b.Status().Listed {
		t.Fatal("the streaming mount was not kept as a mount created on the fly")
	}
	src.Write([]byte("b2"))
	r.until("b2", nil)

	// With a reconnect grace of 0, it goes once the source leaves.
	src.Close()
	r.untilEnd()
	waitFor(t, "the kept mount's removal", func() bool { return reg.Lookup("/b") == nil })
}

func TestReloadListsAMountCreatedOnTheFly(t *testing.T) {
	reg, _ := fallbackRegistry(t)
	src := feed(t, reg.ForSource("/x"), "audio/mpeg", "x1")
	x := reg.Lookup("/x")
	got := reload(t, reg, testMount("").MountSettings, listed("/x", ""))
	if !slices.Equal(got.Listed, []string{"/x"}) || reg.Lookup("/x") != x || !x.Status().Listed {
		t.Fatalf("Reloaded = %+v, listed = %t", got, x.Status().Listed)
	}
	if reg.Dynamic() != 0 {
		t.Errorf("%d mounts created on the fly remain", reg.Dynamic())
	}
	src.Close()
	if reg.Lookup("/x") != x {
		t.Error("the listed mount was removed when its source left")
	}
}

func TestReloadSwitchesFallback(t *testing.T) {
	reg, logs := fallbackRegistry(t, [2]string{"/live", "/one"}, [2]string{"/one", ""}, [2]string{"/two", ""})
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	one := feed(t, reg.Lookup("/one"), "audio/mpeg", "o1")
	two := feed(t, reg.Lookup("/two"), "audio/mpeg", "t1")
	defer one.Close()
	defer two.Close()
	live := reg.Lookup("/live")
	r := join(t, live, writer(one, "o1"))
	r.until("o2", writer(one, "o2"))

	got := reload(t, reg, testMount("").MountSettings, listed("/live", "/two"), listed("/one", ""), listed("/two", ""))
	if !slices.Equal(got.Fallback, []string{"/live"}) {
		t.Errorf("Reloaded = %+v", got)
	}
	r.until("t2", writer(two, "t2"))
	one.Write([]byte("o3"))
	r.until("t3", writer(two, "t3"))
	if strings.Contains(string(r.got), "o3") {
		t.Errorf("the listener still received the old fallback: %q", r.got)
	}

	// Without a fallback, the stream ends.
	reload(t, reg, testMount("").MountSettings, listed("/live", ""), listed("/one", ""), listed("/two", ""))
	r.untilEnd()
}

func TestReloadRemovesAMountPlayingItsFallback(t *testing.T) {
	reg, _ := fallbackRegistry(t, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	auto := feed(t, reg.Lookup("/auto"), "audio/mpeg", "a1")
	defer auto.Close()
	r := join(t, reg.Lookup("/live"), writer(auto, "a1"))
	r.until("a2", writer(auto, "a2"))

	got := reload(t, reg, testMount("").MountSettings, listed("/auto", ""))
	if !slices.Equal(got.Removed, []string{"/live"}) {
		t.Errorf("Reloaded = %+v", got)
	}
	r.untilEnd()
}

func TestReloadBufferSizePending(t *testing.T) {
	reg, _ := fallbackRegistry(t, [2]string{"/a", ""}, [2]string{"/b", ""})
	src := feed(t, reg.Lookup("/a"), "audio/mpeg", "a1")
	defer src.Close()
	a, b := listed("/a", ""), listed("/b", "")
	a.BufferSize *= 2
	b.BufferSize *= 2
	got := reload(t, reg, testMount("").MountSettings, a, b)
	// /b has no stream, so its new size applies at once.
	if !slices.Equal(got.PendingBuffer, []string{"/a"}) {
		t.Errorf("Reloaded = %+v", got)
	}
}
