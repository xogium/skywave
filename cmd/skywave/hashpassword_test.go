// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"fmt"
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
	if got := hashPassword(nil, strings.NewReader("pw\npw\n"), true, &stdout, &stderr); got != exitOK {
		t.Fatalf("status = %d, stderr: %s", got, stderr.String())
	}
	if !strings.Contains(stderr.String(), "It will be visible as you type") || !strings.Contains(stderr.String(), "Type it again") {
		t.Errorf("interactive prompt = %q", stderr.String())
	}
	h, err := auth.ParseHash(strings.TrimSpace(stdout.String()))
	if err != nil || !h.Verify([]byte("pw")) {
		t.Errorf("the hash %q does not verify the password: %v", stdout.String(), err)
	}
}

// TestHashPasswordInteractiveMismatch checks that a password typed
// differently the second time is refused, with no hash printed.
func TestHashPasswordInteractiveMismatch(t *testing.T) {
	for _, stdin := range []string{"pw\npx\n", "pw\n"} {
		var stdout, stderr bytes.Buffer
		if got := hashPassword(nil, strings.NewReader(stdin), true, &stdout, &stderr); got != exitFailure || stdout.Len() != 0 {
			t.Errorf("input %q: status %d, stdout %q, want a failure and nothing printed", stdin, got, stdout.String())
		}
	}
}

func TestHashPasswordCosts(t *testing.T) {
	var stdout, stderr bytes.Buffer
	status := hashPassword([]string{"-memory", "2", "-time", "1", "-threads", "2"}, strings.NewReader("pw\n"), false, &stdout, &stderr)
	if status != exitOK {
		t.Fatalf("status = %d, stderr: %s", status, stderr.String())
	}
	h, err := auth.ParseHash(strings.TrimSuffix(stdout.String(), "\n"))
	if err != nil {
		t.Fatalf("output %q is not a valid hash: %v", stdout.String(), err)
	}
	if p := h.Params(); p.Memory != 2048 || p.Time != 1 || p.Threads != 2 {
		t.Errorf("hash parameters = %+v, want 2048 KiB, 1 pass and 2 lanes", p)
	}
	if !h.Verify([]byte("pw")) {
		t.Error("the hash does not verify the password")
	}
}

func TestHashPasswordCostBounds(t *testing.T) {
	tests := []struct {
		args []string
		want string // Empty when the values are accepted.
	}{
		{[]string{"-memory", "1", "-time", "1", "-threads", "128"}, ""},
		{[]string{"-memory", "1024", "-time", "64", "-threads", "255"}, ""},
		{[]string{"-memory", "0"}, "-memory must be between 1 and 1024 MiB, but it is 0."},
		{[]string{"-memory", "1025"}, "-memory must be between 1 and 1024 MiB, but it is 1025."},
		{[]string{"-time", "0"}, "-time must be between 1 and 64, but it is 0."},
		{[]string{"-time", "65"}, "-time must be between 1 and 64, but it is 65."},
		{[]string{"-threads", "0"}, "-threads must be between 1 and 255, but it is 0."},
		{[]string{"-threads", "256"}, "-threads must be between 1 and 255, but it is 256."},
		{[]string{"-memory", "1", "-threads", "129"}, "-memory must be at least 8 KiB per lane, so with -threads 129 it must be at least 2 MiB, but it is 1."},
	}
	for _, tt := range tests {
		fs := flagValues(t, tt.args)
		p, err := hashParams(fs[0], fs[1], fs[2])
		if tt.want == "" {
			if err != nil {
				t.Errorf("%v: refused with %v", tt.args, err)
				continue
			}
			// auth must accept what the command accepts.
			if _, err := auth.HashPassword([]byte("x"), smallest(p), bytes.NewReader(make([]byte, 64))); err != nil {
				t.Errorf("%v: auth refused the parameters %+v: %v", tt.args, p, err)
			}
			continue
		}
		var stdout, stderr bytes.Buffer
		if status := hashPassword(tt.args, strings.NewReader("pw\n"), false, &stdout, &stderr); status != exitUsage {
			t.Errorf("%v: status %d, want %d", tt.args, status, exitUsage)
		}
		if got := stderr.String(); got != "skywave hash-password: "+tt.want+"\n" {
			t.Errorf("%v: stderr = %q, want %q", tt.args, got, tt.want)
		}
		if stdout.Len() != 0 {
			t.Errorf("%v: printed %q despite refusing", tt.args, stdout.String())
		}
	}
}

// flagValues returns the -memory, -time and -threads values args give,
// with the defaults for the others.
func flagValues(t *testing.T, args []string) [3]uint {
	t.Helper()
	v := [3]uint{64, 3, 4}
	for i := 0; i+1 < len(args); i += 2 {
		var n uint
		if _, err := fmt.Sscan(args[i+1], &n); err != nil {
			t.Fatal(err)
		}
		switch args[i] {
		case "-memory":
			v[0] = n
		case "-time":
			v[1] = n
		case "-threads":
			v[2] = n
		}
	}
	return v
}

// smallest keeps p's lanes but lowers its memory and passes to the least
// auth allows for them, so that checking the parameters is cheap. The
// bounds on memory and passes are checked separately against auth's
// limits above.
func smallest(p auth.Params) auth.Params {
	p.Memory = max(auth.MinMemoryPerThread*uint32(p.Threads), 8)
	p.Time = 1
	return p
}
