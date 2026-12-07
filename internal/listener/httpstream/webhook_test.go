// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/config"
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
	waitFor(t, "listener_remove", func() bool {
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
	waitFor(t, "the refusal to be logged", func() bool {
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
	waitFor(t, "the time limit to be logged", func() bool {
		return strings.Contains(h.logs.String(), "the time the mount's webhook allowed it has passed")
	})
	waitFor(t, "listener_remove", func() bool { return len(hook.actions("listener_remove")) == 1 })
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
	waitFor(t, "the failure to be logged", func() bool { return strings.Contains(h.logs.String(), "SW-LISTENER-WEBHOOK-FAILED") })
	// A login is enough on its own.
	alice := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("alice:wonderland"))
	_, _, head = h.get(t, "GET /live HTTP/1.1\r\n"+alice)
	if !strings.HasPrefix(head, "HTTP/1.1 404 Not Found\r\n") {
		t.Errorf("a right login got %q, want 404 for a mount without a source", head)
	}
}
