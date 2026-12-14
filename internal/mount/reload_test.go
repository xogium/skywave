// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/audiofile/audiofiletest"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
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
	eventually.True(r.t, time.Second, "the listener's stream to end", func() bool {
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
	eventually.True(t, time.Second, "the kept mount's removal", func() bool { return reg.Lookup("/b") == nil })
}

// keptRegistry returns a registry with /a, and /b with its own source
// password, listener allow list, takeover, reconnect grace and fallback,
// streaming source and listener, after a reload that removed /b's table
// with mounts created on the fly allowed up to maxDynamic.
func keptRegistry(t *testing.T, maxDynamic int) (*Registry, *Mount, *Source, *reader) {
	t.Helper()
	reg, _ := fallbackRegistryWith(t, func(mc *config.Mount) {
		if mc.Path != "/b" {
			return
		}
		mc.SourcePasswordHash = otherHash
		mc.ListenerAllowFrom = []string{"192.0.2.0/24"}
		mc.OnSourceConflict = config.ConflictReplace
		mc.ReconnectGrace = config.Duration(time.Minute)
	}, [2]string{"/a", ""}, [2]string{"/b", "/a"})
	feed(t, reg.Lookup("/a"), "audio/mpeg", "a1")
	b := reg.Lookup("/b")
	src := feed(t, b, "audio/mpeg", "b1")
	r := join(t, b, nil)
	r.until("b1", nil)
	u, err := reg.Prepare(testMount("").MountSettings, []config.Mount{listed("/a", "")}, maxDynamic)
	if err != nil {
		t.Fatal(err)
	}
	if got := reg.Apply(u); !slices.Equal(got.Kept, []string{"/b"}) {
		t.Fatalf("Reloaded = %+v", got)
	}
	return reg, b, src, r
}

func TestReloadKeptMountKeepsItsSettings(t *testing.T) {
	reg, b, src, r := keptRegistry(t, 4)
	if reg.Lookup("/b") != b || b.Status().Listed {
		t.Fatal("the streaming mount was not kept as a mount created on the fly")
	}
	if b.Config().SourcePasswordHash != otherHash || b.SourceHash() == reg.dynamicSettings.Load().defaults.hash {
		t.Error("the kept mount took the mount_defaults source password")
	}
	if b.Access().AllowsAddr(netip.MustParseAddr("198.51.100.1")) {
		t.Error("the kept mount lost its listener_allow_from and admits any address")
	}
	if !b.Access().AllowsAddr(netip.MustParseAddr("192.0.2.1")) {
		t.Error("the kept mount refuses an address its listener_allow_from allows")
	}
	if got := b.Config().OnSourceConflict; got != config.ConflictReplace {
		t.Errorf("the kept mount's on_source_conflict is %q", got)
	}
	// A second reload leaves it as it is.
	reload(t, reg, testMount("").MountSettings, listed("/a", ""))
	if b.Access().AllowsAddr(netip.MustParseAddr("198.51.100.1")) {
		t.Error("a second reload gave the kept mount the mount_defaults")
	}
	src.Write([]byte("b2"))
	r.until("b2", nil)
}

func TestReloadKeptMountTakesNoNewSource(t *testing.T) {
	reg, b, src, r := keptRegistry(t, 4)
	if _, err := reg.ForSource("/b").Attach("audio/mpeg", noStop); !errors.Is(err, ErrRemoved) {
		t.Errorf("a new source's Attach = %v, want ErrRemoved", err)
	}
	src.Write([]byte("b2"))
	r.until("b2", nil)
	if b.Feed() == nil {
		t.Error("the refused source took the kept mount over")
	}
}

func TestReloadKeptMountEndsWithItsSource(t *testing.T) {
	reg, b, src, r := keptRegistry(t, 4)
	// Neither its reconnect_grace nor its fallback holds the listeners.
	src.Close()
	r.untilEnd()
	if reg.Lookup("/b") != nil || reg.Dynamic() != 0 {
		t.Fatal("the kept mount was not removed when its source left")
	}
	// The path now follows the current configuration.
	n := reg.ForSource("/b")
	if n == nil || n == b || n.SourceHash() != reg.dynamicSettings.Load().defaults.hash {
		t.Fatal("a source for the path did not get a new mount with the mount_defaults")
	}
	feed(t, n, "audio/mpeg", "n1").Close()
}

func TestReloadKeptMountWithoutMountsOnTheFly(t *testing.T) {
	reg, _, src, r := keptRegistry(t, 0)
	src.Close()
	r.untilEnd()
	if reg.ForSource("/b") != nil {
		t.Error("a source could use the removed path with server.max_mounts at 0")
	}
}

func TestReloadListsAKeptMountAgain(t *testing.T) {
	reg, b, src, _ := keptRegistry(t, 4)
	mc := listed("/b", "")
	mc.OnSourceConflict = config.ConflictReplace
	got := reload(t, reg, testMount("").MountSettings, listed("/a", ""), mc)
	if !slices.Equal(got.Listed, []string{"/b"}) || reg.Lookup("/b") != b || !b.Status().Listed {
		t.Fatalf("Reloaded = %+v", got)
	}
	if !b.Access().AllowsAddr(netip.MustParseAddr("198.51.100.1")) {
		t.Error("the mount listed again kept its removed table's settings")
	}
	next, err := b.Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatalf("a source for the mount listed again: Attach = %v", err)
	}
	src.Close()
	next.Close()
	if reg.Lookup("/b") != b {
		t.Error("the mount listed again was removed when its source left")
	}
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
	eventually.True(t, time.Second, "fallback_started", func() bool { return len(fallbackEvents(reg)) == 1 })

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
	// Each reload ended a fallback that fallback_started had named.
	want := []string{"fallback_started /live", "fallback_ended /live reload", "fallback_started /live", "fallback_ended /live reload"}
	if got := fallbackEvents(reg); !slices.Equal(got, want) {
		t.Errorf("the events are %q, want %q", got, want)
	}
}

func TestReloadRemovesAMountPlayingItsFallback(t *testing.T) {
	reg, _ := fallbackRegistry(t, [2]string{"/live", "/auto"}, [2]string{"/auto", ""})
	auto := feed(t, reg.Lookup("/auto"), "audio/mpeg", "a1")
	defer auto.Close()
	r := join(t, reg.Lookup("/live"), writer(auto, "a1"))
	r.until("a2", writer(auto, "a2"))
	eventually.True(t, time.Second, "fallback_started", func() bool { return len(fallbackEvents(reg)) == 1 })

	got := reload(t, reg, testMount("").MountSettings, listed("/auto", ""))
	if !slices.Equal(got.Removed, []string{"/live"}) {
		t.Errorf("Reloaded = %+v", got)
	}
	r.untilEnd()
	if got, want := fallbackEvents(reg), []string{"fallback_started /live", "fallback_ended /live reload"}; !slices.Equal(got, want) {
		t.Errorf("the events are %q, want %q", got, want)
	}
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

// TestReloadRemovesMountBeingAttached checks that a source handler that
// looked a mount up before a reload removed it, as one does before the
// slow password check, cannot attach to it afterwards, and that a table
// added back later gives a new mount that takes sources.
func TestReloadRemovesMountBeingAttached(t *testing.T) {
	reg, _ := fallbackRegistry(t, [2]string{"/a", ""})
	m := reg.ForSource("/a")
	reload(t, reg, testMount("").MountSettings)
	if src, err := m.Attach("audio/mpeg", noStop); !errors.Is(err, ErrRemoved) {
		if err == nil {
			src.Close()
		}
		t.Fatalf("Attach to a mount the reload removed = %v, want ErrRemoved", err)
	}
	if m.Feed() != nil {
		t.Error("the removed mount has a source")
	}
	reload(t, reg, testMount("").MountSettings, testMount("/a"))
	src, err := reg.ForSource("/a").Attach("audio/mpeg", noStop)
	if err != nil {
		t.Fatalf("Attach to /a after its table was added back = %v", err)
	}
	src.Close()
}

// stalledWriter is a log that cannot be written until release is closed.
// It sends on started when a line is written to it.
type stalledWriter struct{ started, release chan struct{} }

func (w stalledWriter) Write(b []byte) (int, error) {
	select {
	case w.started <- struct{}{}:
	default:
	}
	<-w.release
	return len(b), nil
}

// TestReloadLogsWithoutLocks checks that a log that cannot be written,
// when a reload reports files that do not fit the stream playing, holds
// up neither requests nor the watchdog's look at the mounts.
func TestReloadLogsWithoutLocks(t *testing.T) {
	mc := listed("/live", "")
	reg, err := NewRegistry(testMount("").MountSettings, []config.Mount{mc}, 0)
	if err != nil {
		t.Fatal(err)
	}
	w := stalledWriter{make(chan struct{}, 1), make(chan struct{})}
	reg.Start(t.Context(), slog.New(slog.NewTextHandler(w, nil)), nil)
	playLive(t, reg.Lookup("/live"), audiofiletest.MP3(50)).play(1)
	file := audiofiletest.Write(t, "other.flac", audiofiletest.FLAC(12))
	mc.PrerollFile, mc.FallbackFile = file, file
	reloaded := make(chan struct{})
	go func() {
		defer close(reloaded)
		reload(t, reg, testMount("").MountSettings, mc)
	}()
	<-w.started
	probed := make(chan struct{})
	go func() {
		defer close(probed)
		reg.Lookup("/live")
		reg.Probe()
	}()
	select {
	case <-probed:
	case <-time.After(5 * time.Second):
		t.Error("the mounts are locked while the reload's log line cannot be written")
	}
	close(w.release)
	<-probed
	<-reloaded
}
