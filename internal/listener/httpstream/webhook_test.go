// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/auth"
	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/eventually"
)

// fakeHook is a listener webhook that records the forms it receives and
// answers with the headers answer returns for each.
type fakeHook struct {
	*httptest.Server
	mu    sync.Mutex
	forms []url.Values
}

func newFakeHook(t *testing.T, answer func(url.Values) map[string]string) *fakeHook {
	t.Helper()
	f := &fakeHook{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("the webhook request is not a form: %v", err)
		}
		f.mu.Lock()
		f.forms = append(f.forms, r.PostForm)
		f.mu.Unlock()
		for k, v := range answer(r.PostForm) {
			w.Header().Set(k, v)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// actions returns the forms received for action.
func (f *fakeHook) actions(action string) []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []url.Values
	for _, v := range f.forms {
		if v.Get("action") == action {
			out = append(out, v)
		}
	}
	return out
}

func TestWebhookAdmits(t *testing.T) {
	hook := newFakeHook(t, func(f url.Values) map[string]string {
		if f.Get("action") == "listener_add" && f.Get("user") == "alice" {
			return map[string]string{"icecast-auth-user": "1", "Icecast-Auth-Message": "hello alice"}
		}
		return map[string]string{"Icecast-Auth-Message": "who are you?"}
	})
	m := testMountWith(t, func(mc *config.Mount) { mc.ListenerWebhookURL = hook.URL + "/auth?token=secret" })
	h := newHarnessFor(t, m, 100)
	src, err := m.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.Write([]byte("abcd"))

	alice := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("alice:wonderland"))
	c, br, head := h.get(t, "GET /live?player=web HTTP/1.1\r\n"+alice)
	if !strings.HasPrefix(head, "HTTP/1.1 200 OK\r\n") {
		t.Fatalf("head = %q, want 200", head)
	}
	if got := readN(t, br, 4); got != "abcd" {
		t.Errorf("burst = %q", got)
	}
	adds := hook.actions("listener_add")
	if len(adds) != 1 {
		t.Fatalf("%d listener_add requests, want 1", len(adds))
	}
	add := adds[0]
	for k, want := range map[string]string{"mount": "/live?player=web", "server": "example.com", "user": "alice", "pass": "wonderland", "ip": "127.0.0.1", "agent": "test-player"} {
		if got := add.Get(k); got != want {
			t.Errorf("listener_add %s = %q, want %q", k, got, want)
		}
	}
	if add.Get("port") == "0" || add.Get("client") == "0" {
		t.Errorf("listener_add lacks the port or client: %v", add)
	}
	if list := m.ListListeners(); len(list) != 1 || strconv.FormatUint(list[0].ID, 10) != add.Get("client") {
		t.Errorf("the client %s sent to the webhook is not the listener's ID: %+v", add.Get("client"), list)
	}

	_ = c.Close() // The listener leaves.
	// Skywave notices at its next write.
	eventually.True(t, 5*time.Second, "listener_remove", func() bool {
		src.Write([]byte("more"))
		return len(hook.actions("listener_remove")) == 1
	})
	remove := hook.actions("listener_remove")[0]
	if remove.Get("client") != add.Get("client") || remove.Get("duration") == "" || remove.Get("user") != "alice" {
		t.Errorf("listener_remove = %v", remove)
	}

	// Refused: 401, the message logged, nothing to remove.
	_, _, head = h.get(t, "GET /live HTTP/1.1")
	if !strings.HasPrefix(head, "HTTP/1.1 401 Unauthorized\r\n") {
		t.Errorf("a refused listener got %q, want 401", head)
	}
	eventually.True(t, 5*time.Second, "the refusal to be logged", func() bool {
		return strings.Contains(h.logs.String(), "SW-LISTENER-WEBHOOK-REFUSED") && strings.Contains(h.logs.String(), `message="who are you?"`)
	})
	if strings.Contains(h.logs.String(), "secret") || strings.Contains(h.logs.String(), "wonderland") {
		t.Errorf("the webhook URL's token or a password was logged:\n%s", h.logs.String())
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(hook.actions("listener_remove")); n != 1 {
		t.Errorf("%d listener_remove requests, want 1: a refused listener was removed", n)
	}
}

func TestWebhookTimeLimit(t *testing.T) {
	hook := newFakeHook(t, func(url.Values) map[string]string {
		return map[string]string{"Icecast-Auth-User": "1", "Icecast-Auth-Timelimit": "1"}
	})
	m := testMountWith(t, func(mc *config.Mount) { mc.ListenerWebhookURL = hook.URL })
	h := newHarnessFor(t, m, 100)
	src, err := m.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.Write([]byte("abcd"))
	start := time.Now()
	_, br, head := h.get(t, "GET /live HTTP/1.1")
	if !strings.HasPrefix(head, "HTTP/1.1 200 OK\r\n") {
		t.Fatalf("head = %q, want 200", head)
	}
	if _, err := io.ReadAll(br); err != nil {
		t.Fatalf("the stream ended with %v, want EOF", err)
	}
	if d := time.Since(start); d < 900*time.Millisecond || d > 4*time.Second {
		t.Errorf("the listener was disconnected after %s, want about 1s", d)
	}
	eventually.True(t, 5*time.Second, "the time limit to be logged", func() bool {
		return strings.Contains(h.logs.String(), "the time the mount's webhook allowed it has passed")
	})
	eventually.True(t, 5*time.Second, "listener_remove", func() bool { return len(hook.actions("listener_remove")) == 1 })
}

// TestListenerDuration checks that a listener is disconnected once the
// mount's max_listener_duration has passed, unless the webhook gave it a
// time of its own.
func TestListenerDuration(t *testing.T) {
	hook := newFakeHook(t, func(url.Values) map[string]string {
		return map[string]string{"Icecast-Auth-User": "1", "Icecast-Auth-Timelimit": "1"}
	})
	for _, tt := range []struct {
		name, hook, want string
		limit            time.Duration
	}{
		{"the mount's", "", "because the mount's max_listener_duration has passed", time.Second},
		{"the webhook's", hook.URL, "because the time the mount's webhook allowed it has passed", time.Hour},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarnessFor(t, testMountWith(t, func(mc *config.Mount) {
				mc.ListenerWebhookURL, mc.MaxListenerDuration = tt.hook, config.Duration(tt.limit)
			}), 100)
			src, err := h.mount.Attach("audio/mpeg", func(error) {})
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			src.Write([]byte("abcd"))
			start := time.Now()
			_, br, _ := h.get(t, "GET /live HTTP/1.1")
			if _, err := io.ReadAll(br); err != nil {
				t.Fatalf("the stream ended with %v, want EOF", err)
			}
			if d := time.Since(start); d < 900*time.Millisecond || d > 4*time.Second {
				t.Errorf("the listener was disconnected after %s, want about 1s", d)
			}
			eventually.True(t, 5*time.Second, "the end to be logged", func() bool { return strings.Contains(h.logs.String(), tt.want) })
		})
	}
}

func TestWebhookFailure(t *testing.T) {
	hook := newFakeHook(t, func(url.Values) map[string]string { return nil })
	hook.Close() // Unreachable from now on.
	users := usersFile(t)
	m := testMountWith(t, func(mc *config.Mount) { mc.ListenerWebhookURL, mc.ListenerUsersFile = hook.URL, users })
	h := newHarnessFor(t, m, 100)
	_, _, head := h.get(t, "GET /live HTTP/1.1")
	if !strings.HasPrefix(head, "HTTP/1.1 503 Service Unavailable\r\n") {
		t.Errorf("head = %q, want 503 while the webhook cannot be reached", head)
	}
	eventually.True(t, 5*time.Second, "the failure to be logged", func() bool { return strings.Contains(h.logs.String(), "SW-LISTENER-WEBHOOK-FAILED") })
	// A login is enough on its own.
	alice := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("alice:wonderland"))
	_, _, head = h.get(t, "GET /live HTTP/1.1\r\n"+alice)
	if !strings.HasPrefix(head, "HTTP/1.1 404 Not Found\r\n") {
		t.Errorf("a right login got %q, want 404 for a mount without a source", head)
	}
}

// TestWebhookBackoff checks that credentials a webhook refuses count
// toward the password backoff of the listener's address, so that the
// webhook is not asked once the address is backed off, and that
// requests without credentials do not count.
func TestWebhookBackoff(t *testing.T) {
	hook := newFakeHook(t, func(url.Values) map[string]string { return nil })
	m := testMountWith(t, func(mc *config.Mount) { mc.ListenerWebhookURL = hook.URL })
	h := newHarnessFor(t, m, 100)
	src, err := m.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	for range 5 {
		if _, _, head := h.get(t, "GET /live HTTP/1.1"); !strings.HasPrefix(head, "HTTP/1.1 401 ") {
			t.Fatalf("a request without credentials got %q, want 401", head)
		}
	}
	wrong := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("mallory:guess"))
	for i := range 3 {
		if _, _, head := h.get(t, "GET /live HTTP/1.1\r\n"+wrong); !strings.HasPrefix(head, "HTTP/1.1 401 ") {
			t.Fatalf("wrong credentials %d got %q, want 401", i+1, head)
		}
	}
	_, _, head := h.get(t, "GET /live HTTP/1.1\r\n"+wrong)
	if !strings.HasPrefix(head, "HTTP/1.1 429 ") || !strings.Contains(head, "Retry-After: ") {
		t.Errorf("credentials from a backed-off address got %q, want 429 with Retry-After", head)
	}
	// The webhook's refusal of a request without credentials is believed
	// for a while, so it is asked once for the five, then once for each
	// of the three with credentials, and not for the backed-off request.
	if n := len(hook.actions("listener_add")); n != 4 {
		t.Errorf("the webhook was asked %d times, want 4", n)
	}
	if !strings.Contains(h.logs.String(), "SW-AUTH-BACKOFF") {
		t.Errorf("the backoff was not logged:\n%s", h.logs.String())
	}
}

// TestWebhookRefusesPerLink checks that a link the webhook refused does
// not keep a good link from the same address out.
func TestWebhookRefusesPerLink(t *testing.T) {
	hook := newFakeHook(t, func(v url.Values) map[string]string {
		if strings.HasSuffix(v.Get("mount"), "?token=good") {
			return map[string]string{"icecast-auth-user": "1"}
		}
		return nil
	})
	m := testMountWith(t, func(mc *config.Mount) { mc.ListenerWebhookURL = hook.URL })
	h := newHarnessFor(t, m, 100)
	src, err := m.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	for range 3 {
		if _, _, head := h.get(t, "GET /live?token=expired HTTP/1.1"); !strings.HasPrefix(head, "HTTP/1.1 401 ") {
			t.Fatalf("the refused link got %q, want 401", head)
		}
	}
	if n := len(hook.actions("listener_add")); n != 1 {
		t.Errorf("the webhook was asked %d times about the refused link, want once", n)
	}
	if _, _, head := h.get(t, "GET /live?token=good HTTP/1.1"); !strings.HasPrefix(head, "HTTP/1.1 200 OK") {
		t.Errorf("a good link from the same address got %q, want 200", head)
	}
}

// TestWebhookAddressLimit checks that a listener its address's limit
// would refuse is refused before the webhook is asked.
func TestWebhookAddressLimit(t *testing.T) {
	hook := newFakeHook(t, func(url.Values) map[string]string { return map[string]string{"icecast-auth-user": "1"} })
	m := testMountWith(t, func(mc *config.Mount) { mc.ListenerWebhookURL = hook.URL })
	h := newHarnessFor(t, m, 100)
	h.handler.SetOptions(Options{WriteTimeout: 5 * time.Second, SendBuffer: 8192, MaxListeners: 100, MaxListenersPerAddress: 1})
	src, err := m.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, _, head := h.get(t, "GET /live HTTP/1.1"); !strings.HasPrefix(head, "HTTP/1.1 200 OK") {
		t.Fatalf("the first listener got %q, want 200", head)
	}
	if _, _, head := h.get(t, "GET /live HTTP/1.1"); !strings.HasPrefix(head, "HTTP/1.1 503 ") {
		t.Errorf("a second listener from the address got %q, want 503", head)
	}
	if n := len(hook.actions("listener_add")); n != 1 {
		t.Errorf("the webhook was asked %d times, want once: not for the listener over the limit", n)
	}
}

// TestWebhookBusyCounted checks that a listener refused because every
// webhook request allowed at once is under way is counted for
// skywave_listener_webhook_busy_total.
func TestWebhookBusyCounted(t *testing.T) {
	release := make(chan struct{})
	var asked sync.WaitGroup
	asked.Add(auth.MaxHookRequests)
	var once sync.Map
	hook := newFakeHook(t, func(v url.Values) map[string]string {
		if v.Get("action") == "listener_add" {
			if _, seen := once.LoadOrStore(v.Get("client"), true); !seen {
				asked.Done()
			}
			<-release
		}
		return map[string]string{"icecast-auth-user": "1"}
	})
	m := testMountWith(t, func(mc *config.Mount) { mc.ListenerWebhookURL = hook.URL })
	h := newHarnessFor(t, m, 100)
	var done sync.WaitGroup
	// From as many addresses, since one address may have only a few
	// webhook requests under way.
	for i := range auth.MaxHookRequests {
		done.Go(func() { h.getFrom(t, "GET /live HTTP/1.1", fmt.Sprintf("192.0.2.%d:40000", i+1)) })
	}
	asked.Wait()
	_, _, head := h.getFrom(t, "GET /live HTTP/1.1", "198.51.100.1:40000")
	close(release)
	done.Wait()
	if !strings.HasPrefix(head, "HTTP/1.1 503 Service Unavailable\r\n") {
		t.Errorf("a listener beyond the webhook requests allowed at once got %q, want 503", head)
	}
	if n := h.counters.WebhookBusy.Load(); n != 1 {
		t.Errorf("counted %d listeners refused as busy, want 1", n)
	}
}

// TestWebhookPerAddressLimit checks that one address cannot have more
// than maxHooksPerAddress webhook requests under way: a listener beyond
// them is refused at once with 503, without the webhook being asked,
// while another address is still served.
func TestWebhookPerAddressLimit(t *testing.T) {
	release := make(chan struct{})
	var asked sync.WaitGroup
	asked.Add(maxHooksPerAddress)
	var once sync.Map
	hook := newFakeHook(t, func(v url.Values) map[string]string {
		if v.Get("action") == "listener_add" && v.Get("ip") == "192.0.2.1" {
			if _, seen := once.LoadOrStore(v.Get("client"), true); !seen {
				asked.Done()
			}
			<-release
		}
		return map[string]string{"icecast-auth-user": "1"}
	})
	m := testMountWith(t, func(mc *config.Mount) { mc.ListenerWebhookURL = hook.URL })
	h := newHarnessFor(t, m, 100)
	src, err := m.Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	var done sync.WaitGroup
	for range maxHooksPerAddress {
		done.Go(func() { h.getFrom(t, "GET /live HTTP/1.1", "192.0.2.1:40000") })
	}
	asked.Wait()
	_, _, head := h.getFrom(t, "GET /live HTTP/1.1", "192.0.2.1:40001")
	if !strings.HasPrefix(head, "HTTP/1.1 503 ") {
		t.Errorf("a listener beyond its address's webhook requests got %q, want 503", head)
	}
	if _, _, head := h.getFrom(t, "GET /live HTTP/1.1", "198.51.100.1:40000"); !strings.HasPrefix(head, "HTTP/1.1 200 OK") {
		t.Errorf("a listener from another address got %q, want 200", head)
	}
	close(release)
	done.Wait()
	if n := len(hook.actions("listener_add")); n != maxHooksPerAddress+1 {
		t.Errorf("the webhook was asked %d times, want %d: not for the listener over its address's limit", n, maxHooksPerAddress+1)
	}
	if !strings.Contains(h.logs.String(), "SW-LISTENER-WEBHOOK-FAILED") {
		t.Error("the refusal was not logged")
	}
}
