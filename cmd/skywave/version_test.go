// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
)

func TestVersionLine(t *testing.T) {
	platform := " for " + runtime.GOOS + "/" + runtime.GOARCH
	tests := []struct {
		name string
		info *debug.BuildInfo
		want string
	}{
		{
			name: "tagged release",
			info: &debug.BuildInfo{
				GoVersion: "go1.27.4",
				Main:      debug.Module{Path: "github.com/xogium/skywave", Version: "v1.2.3"},
				Settings: []debug.BuildSetting{
					{Key: "vcs.revision", Value: "0123456789abcdef0123456789abcdef01234567"},
					{Key: "vcs.modified", Value: "false"},
				},
			},
			want: "skywave v1.2.3, commit 0123456789ab, built with go1.27.4" + platform,
		},
		{
			name: "modified working tree",
			info: &debug.BuildInfo{
				GoVersion: "go1.27.4",
				Main:      debug.Module{Version: "v0.0.0-20261210083921-efd8c803291c+dirty"},
				Settings: []debug.BuildSetting{
					{Key: "vcs.revision", Value: "efd8c803291c29961d3914fb76e0ede69fba2557"},
					{Key: "vcs.modified", Value: "true"},
				},
			},
			want: "skywave v0.0.0-20261210083921-efd8c803291c+dirty, commit efd8c803291c with uncommitted changes, built with go1.27.4" + platform,
		},
		{
			name: "no version control information",
			info: &debug.BuildInfo{GoVersion: "go1.27.4", Main: debug.Module{Version: "(devel)"}},
			want: "skywave (devel), unknown commit, built with go1.27.4" + platform,
		},
		{
			name: "no build information",
			info: nil,
			want: "skywave (devel), unknown commit, built with " + runtime.Version() + platform,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := versionLine(tt.info); got != tt.want {
				t.Errorf("versionLine() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRunVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if status := run([]string{"version"}, &stdout, &stderr); status != exitOK {
		t.Fatalf("skywave version returned %d, stderr %q", status, stderr.String())
	}
	if !strings.HasPrefix(stdout.String(), "skywave ") || !strings.HasSuffix(stdout.String(), "\n") {
		t.Errorf("skywave version printed %q, want one line starting with \"skywave \"", stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if status := run([]string{"version", "extra"}, &stdout, &stderr); status != exitUsage {
		t.Errorf("skywave version extra returned %d, want %d", status, exitUsage)
	}
	if !strings.Contains(stderr.String(), "takes no arguments") {
		t.Errorf("skywave version extra wrote %q to stderr, want it to say it takes no arguments", stderr.String())
	}
}
