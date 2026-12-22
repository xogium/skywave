// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// sampleLine matches a sample or comment line of the text format.
var sampleLine = regexp.MustCompile(`^(# (HELP|TYPE) [a-z_]+ .+|[a-z_]+(\{[a-z_]+="[^"\\\n]*"(,[a-z_]+="[^"\\\n]*")*\})? [-+0-9.eE]+|NaN|\+Inf|-Inf)$`)

// getMetrics fetches /metrics from addr and returns the status and body.
func getMetrics(ctx context.Context, t *testing.T, addr string) (int, string, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+MetricsPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // Test cleanup.
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(body)
}

func TestMetrics(t *testing.T) {
	var logs observetest.Logs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	listen := fmt.Sprintf("%q", addr)
	s, path := reloadable(t, &logs, listen, "\n[[mount]]\npath = \"/live\"\n")
	_, done := start(ctx, t, s)

	status, ctype, body := getMetrics(ctx, t, addr)
	if status != http.StatusOK || ctype != observe.MetricContentType {
		t.Fatalf("GET /metrics: %d %q", status, ctype)
	}
	for _, want := range []string{
		`skywave_build_info{version="`,
		"skywave_listeners 0\n",
		"skywave_max_listeners ",
		"skywave_mounts 1\n",
		`skywave_mount_listeners{mount="/live"} 0`,
		`skywave_mount_listed{mount="/live"} 1`,
		`skywave_mount_source_connected{mount="/live"} 0`,
		`skywave_mount_media_seconds_total{mount="/live"} 0`,
		`skywave_reloads_total{result="applied"} 0`,
		`skywave_listener_refusals_total{reason="limit"} 0`,
		"skywave_art_bytes 0\n",
		"skywave_connections ",
		"skywave_max_connections ",
		"skywave_password_backoff_groups 0\n",
		`skywave_connection_refusals_total{reason="open_file_limit"} 0`,
		`skywave_connection_refusals_total{reason="per_address"} 0`,
		`skywave_connection_refusals_total{reason="http3_handshakes"} 0`,
		"skywave_accept_errors_total 0\n",
		"skywave_listener_webhook_busy_total 0\n",
		"skywave_event_webhook_events_total{result=\"sent\"} 0\n",
		"skywave_event_webhook_events_total{result=\"failed\"} 0\n",
		"skywave_event_webhook_events_total{result=\"dropped\"} 0\n",
		"skywave_log_lines_suppressed_total ",
		`skywave_mount_buffer_bytes{mount="/live"} 0`,
		`skywave_mount_hls_bytes{mount="/live"} 0`,
		`skywave_mount_hls_disk_bytes{mount="/live"} 0`,
		`skywave_mount_art_bytes{mount="/live"} 0`,
		"skywave_go_heap_live_bytes ",
		"skywave_go_goroutines ",
		"skywave_go_gc_cycles_total ",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the metrics lack %q:\n%s", want, body)
		}
	}
	if runtime.GOOS != "windows" {
		for _, want := range []string{"skywave_process_open_fds ", "skywave_process_max_fds ", "skywave_process_cpu_seconds_total "} {
			if !strings.Contains(body, want) {
				t.Errorf("the metrics lack %q:\n%s", want, body)
			}
		}
	}
	if strings.Contains(body, "skywave_go_memory_limit_bytes") {
		t.Errorf("the metrics give a memory limit although none is set:\n%s", body)
	}
	if strings.Contains(body, "skywave_mount_source_start_time_seconds") {
		t.Errorf("a mount without a source has a source start time:\n%s", body)
	}
	for _, line := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
		if !sampleLine.MatchString(line) {
			t.Errorf("the line %q is not in the text format", line)
		}
	}

	// A source with a de-jitter buffer reports the buffer.
	src, err := s.mounts.Lookup("/live").Attach("audio/mpeg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	src.SetDejitter(func() mount.Dejitter {
		return mount.Dejitter{Target: 2 * time.Second, Depth: 1500 * time.Millisecond, Underruns: 3}
	})
	src.SetLink(func() mount.Link {
		return mount.Link{RTT: 25 * time.Millisecond, Latency: 120 * time.Millisecond, Received: 900, Lost: 7, Retransmitted: 6, Dropped: 1}
	})
	src.SetTiming(mount.Timing{Audio: time.Minute, Speed: 1, Silence: 45 * time.Second})
	_, _, body = getMetrics(ctx, t, addr)
	for _, want := range []string{
		`skywave_mount_source_srt_rtt_seconds{mount="/live"} 0.025`,
		`skywave_mount_source_srt_latency_seconds{mount="/live"} 0.12`,
		`skywave_mount_source_srt_packets_received_total{mount="/live"} 900`,
		`skywave_mount_source_srt_packets_lost_total{mount="/live"} 7`,
		`skywave_mount_source_srt_packets_retransmitted_total{mount="/live"} 6`,
		`skywave_mount_source_srt_packets_dropped_total{mount="/live"} 1`,
		`skywave_mount_source_dejitter_depth_seconds{mount="/live"} 1.5`,
		`skywave_mount_source_silence_seconds{mount="/live"} 45`,
		`skywave_mount_source_dejitter_underruns_total{mount="/live"} 3`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the metrics lack %q:\n%s", want, body)
		}
	}
	src.Close()

	// A reload that trusts no local address refuses the next scrape.
	writeTOML(t, path, listen, "metrics_from = [\"192.0.2.0/24\"]\n\n[[mount]]\npath = \"/live\"\n")
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	status, _, body = getMetrics(ctx, t, addr)
	if status != http.StatusForbidden || strings.Contains(body, "skywave_") {
		t.Errorf("a refused scrape got %d:\n%s", status, body)
	}
	waitLog(t, &logs, "SW-METRICS-REFUSED")

	writeTOML(t, path, listen, "\n[[mount]]\npath = \"/live\"\n")
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, body = getMetrics(ctx, t, addr); !strings.Contains(body, `skywave_reloads_total{result="applied"} 2`) {
		t.Errorf("the reloads were not counted:\n%s", body)
	}
	cancel()
	if err := wait(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// TestMetricsThroughProxy checks that a request that came through a
// proxy whose client Skywave cannot tell is refused the metrics, even
// though its address, the proxy's, is in server.metrics_from, while a
// request from that address itself, and one a trusted proxy names a
// listed client for, are answered.
func TestMetricsThroughProxy(t *testing.T) {
	for _, tt := range []struct {
		name    string
		trusted []string
		headers map[string]string
		want    int
	}{
		{"a client of the loopback address", nil, nil, http.StatusOK},
		{"a proxy not in trusted_proxies", nil, map[string]string{"X-Forwarded-For": "203.0.113.9"}, http.StatusForbidden},
		{"a proxy not in trusted_proxies, with X-Real-IP", nil, map[string]string{"X-Real-IP": "203.0.113.9"}, http.StatusForbidden},
		{"a proxy not in trusted_proxies, with Forwarded", nil, map[string]string{"Forwarded": "for=203.0.113.9"}, http.StatusForbidden},
		{"a trusted proxy that names no client", []string{"127.0.0.1"}, map[string]string{"X-Forwarded-For": "unix:"}, http.StatusForbidden},
		{"a trusted proxy that names an outside client", []string{"127.0.0.1"}, map[string]string{"X-Forwarded-For": "203.0.113.9"}, http.StatusForbidden},
		{"a trusted proxy that names a listed client", []string{"127.0.0.1"}, map[string]string{"X-Forwarded-For": "::1"}, http.StatusOK},
		{"a trusted proxy's own request", []string{"127.0.0.1"}, nil, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig(1)
			cfg.Server.TrustedProxies = tt.trusted
			var logs observetest.Logs
			s := mustNew(t, cfg, observe.NewLogger(&logs, observe.Options{}))
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, MetricsPath, nil)
			req.RemoteAddr = "127.0.0.1:40000"
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			s.forwarded(http.HandlerFunc(s.serveMetrics)).ServeHTTP(w, req)
			if w.Code != tt.want {
				t.Errorf("answered %d, want %d", w.Code, tt.want)
			}
		})
	}
}
