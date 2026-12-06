// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/auth"
)

func TestHashPassword(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := hashPassword(nil, strings.NewReader("s3cret pass\r\nignored second line\n"), false, &stdout, &stderr)
	if status != exitOK {
		t.Fatalf("status = %d, stderr: %s", status, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("non-interactive run wrote to stderr: %q", stderr.String())
	}
	h, err := auth.ParseHash(strings.TrimSuffix(stdout.String(), "\n"))
	if err != nil {
		t.Fatalf("output %q is not a valid hash: %v", stdout.String(), err)
	}
	if h.Params() != auth.DefaultParams() {
		t.Errorf("hash parameters = %+v, want the defaults", h.Params())
	}
	if !h.Verify([]byte("s3cret pass")) {
		t.Error("the hash does not verify the password without its line ending")
	}
}

func TestHashPasswordInputErrors(t *testing.T) {
	tests := []struct {
		name  string
		args  []string
		input string
		want  int
		msg   string
	}{
		{name: "empty input", input: "", want: exitFailure, msg: "held no password"},
		{name: "empty line", input: "\n", want: exitFailure, msg: "held no password"},
		{name: "too long", input: strings.Repeat("x", maxPasswordLen+1) + "\n", want: exitFailure, msg: "longer than 1024 bytes"},
		{name: "too long without newline", input: strings.Repeat("x", maxPasswordLen+5), want: exitFailure, msg: "longer than 1024 bytes"},
		{name: "password as argument", args: []string{"hunter2"}, want: exitUsage, msg: "not on the command line"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if got := hashPassword(tt.args, strings.NewReader(tt.input), false, &stdout, &stderr); got != tt.want {
				t.Errorf("status = %d, want %d", got, tt.want)
			}
			if !strings.Contains(stderr.String(), tt.msg) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tt.msg)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing", stdout.String())
			}
		})
	}
}

func TestHashPasswordLongestAccepted(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if got := hashPassword(nil, strings.NewReader(strings.Repeat("x", maxPasswordLen)), false, &stdout, &stderr); got != exitOK {
		t.Errorf("a %d byte password was refused: %s", maxPasswordLen, stderr.String())
	}
}

func TestHashPasswordInteractivePrompt(t *testing.T) {
	var stdout, stderr bytes.Buffer
	hashPassword(nil, strings.NewReader("pw\n"), true, &stdout, &stderr)
	if !strings.Contains(stderr.String(), "It will be visible as you type") {
		t.Errorf("interactive prompt = %q", stderr.String())
	}
}
