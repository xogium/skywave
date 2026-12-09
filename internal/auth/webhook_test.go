// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// hookServer records the forms posted to it and answers with headers.
type hookServer struct {
	*httptest.Server
	mu      sync.Mutex
	forms   []url.Values
	headers map[string]string
}

func newHookServer(t *testing.T, headers map[string]string, delay time.Duration) *hookServer {
	t.Helper()
	s := &hookServer{headers: headers}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("the webhook request is not a form: %v", err)
		}
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Errorf("the webhook request is %s with Content-Type %q", r.Method, r.Header.Get("Content-Type"))
		}
		s.mu.Lock()
		s.forms = append(s.forms, r.PostForm)
		s.mu.Unlock()
		time.Sleep(delay)
		for k, v := range s.headers {
			w.Header().Set(k, v)
		}
		_, _ = w.Write([]byte("ignored body")) // The test only reads headers.
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *hookServer) form(i int) url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i >= len(s.forms) {
		return nil
	}
	return s.forms[i]
}

var testFields = HookFields{
	Mount: "/live?player=web", Server: "radio.example.com", Port: 8000, Client: 42,
	User: "alice", Pass: "wonderland", IP: "192.0.2.7", Agent: "test-player/1.0",
}

func TestHookAdd(t *testing.T) {
	srv := newHookServer(t, map[string]string{"icecast-auth-user": "1", "icecast-auth-message": "welcome", "icecast-auth-timelimit": "90"}, 0)
	c := NewHookClient()
	a, err := c.Add(context.Background(), srv.URL+"/auth?token=secret", testFields)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Allowed || a.Message != "welcome" || a.TimeLimit != 90*time.Second || a.BadTimeLimit != "" {
		t.Errorf("Add = %+v", a)
	}
	want := url.Values{
		"action": {"listener_add"}, "mount": {"/live?player=web"}, "server": {"radio.example.com"}, "port": {"8000"},
		"client": {"42"}, "user": {"alice"}, "pass": {"wonderland"}, "ip": {"192.0.2.7"}, "agent": {"test-player/1.0"},
	}
	if got := srv.form(0); got.Encode() != want.Encode() {
		t.Errorf("form = %v, want %v", got, want)
	}

	if err := c.Remove(context.Background(), srv.URL, testFields, 61500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if got := srv.form(1); got.Get("action") != "listener_remove" || got.Get("duration") != "61" || got.Get("client") != "42" {
		t.Errorf("remove form = %v", got)
	}
}

func TestParseHookAnswer(t *testing.T) {
	cases := []struct {
		headers map[string]string
		want    HookAnswer
	}{
		{map[string]string{}, HookAnswer{}},
		{map[string]string{"Icecast-Auth-User": " 1 "}, HookAnswer{Allowed: true}},
		{map[string]string{"Icecast-Auth-User": "0", "Icecast-Auth-Message": "banned"}, HookAnswer{Message: "banned"}},
		{map[string]string{"Icecast-Auth-User": "yes"}, HookAnswer{}},
		{map[string]string{"Icecast-Auth-User": "1", "Icecast-Auth-Timelimit": "0"}, HookAnswer{Allowed: true, BadTimeLimit: "0"}},
		{map[string]string{"Icecast-Auth-User": "1", "Icecast-Auth-Timelimit": "soon"}, HookAnswer{Allowed: true, BadTimeLimit: "soon"}},
		{map[string]string{"Icecast-Auth-User": "1", "Icecast-Auth-Timelimit": "99999999999999"}, HookAnswer{Allowed: true, BadTimeLimit: "99999999999999"}},
		{map[string]string{"Icecast-Auth-Message": strings.Repeat("é", 200)}, HookAnswer{Message: strings.Repeat("é", 128)}},
	}
	for _, c := range cases {
		h := http.Header{}
		for k, v := range c.headers {
			h.Set(k, v)
		}
		if got := ParseHookAnswer(h); got != c.want {
			t.Errorf("ParseHookAnswer(%v) = %+v, want %+v", c.headers, got, c.want)
		}
	}
}

func TestHookFailures(t *testing.T) {
	slow := newHookServer(t, map[string]string{"Icecast-Auth-User": "1"}, 300*time.Millisecond)
	_, err := newHookClient(100*time.Millisecond).Add(context.Background(), slow.URL+"/auth?token=secret", testFields)
	if err == nil {
		t.Fatal("a webhook slower than the timeout did not fail")
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), slow.URL) {
		t.Errorf("the error names the webhook's URL: %v", err)
	}

	redirect := httptest.NewServer(http.RedirectHandler("http://192.0.2.1/elsewhere", http.StatusFound))
	defer redirect.Close()
	a, err := NewHookClient().Add(context.Background(), redirect.URL, testFields)
	if err != nil || a.Allowed {
		t.Errorf("a redirect gave %+v, %v; want a refusal without following it", a, err)
	}

	if _, err := NewHookClient().Add(context.Background(), "http://[::1]:0/", testFields); err == nil {
		t.Error("an unreachable webhook did not fail")
	}
}

// TestHookConcurrency checks that at most MaxHookRequests webhook
// requests are under way at once, and that a listener_add request that
// cannot get one in time fails with ErrHookBusy without being sent.
func TestHookConcurrency(t *testing.T) {
	var mu sync.Mutex
	inFlight, most, sent := 0, 0, 0
	unblock := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		mu.Lock()
		inFlight++
		sent++
		most = max(most, inFlight)
		mu.Unlock()
		<-unblock
		mu.Lock()
		inFlight--
		mu.Unlock()
	}))
	defer srv.Close()
	c := newHookClient(10 * time.Second)
	c.wait = 100 * time.Millisecond
	const extra = 5
	errs := make(chan error, MaxHookRequests+extra)
	var wg sync.WaitGroup
	for range MaxHookRequests + extra {
		wg.Go(func() {
			_, err := c.Add(context.Background(), srv.URL, HookFields{})
			errs <- err
		})
	}
	busy := 0
	for range extra {
		if err := <-errs; errors.Is(err, ErrHookBusy) {
			busy++
		} else {
			t.Errorf("a request beyond the limit returned %v, want ErrHookBusy", err)
		}
	}
	close(unblock)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("a request within the limit failed: %v", err)
		}
	}
	if busy != extra || most > MaxHookRequests || sent != MaxHookRequests {
		t.Errorf("%d requests were busy, %d sent and at most %d under way, want %d, %d and at most %d", busy, sent, most, extra, MaxHookRequests, MaxHookRequests)
	}
}
