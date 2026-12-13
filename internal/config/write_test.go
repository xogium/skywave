// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"testing"
	"time"
)

func TestTOMLValue(t *testing.T) {
	for _, tt := range []struct {
		in   any
		want string
	}{
		{`a"b\c`, `"a\"b\\c"`},
		{"tab\there", `"tab\u0009here"`},
		{"é", `"é"`},
		{8000, "8000"},
		{true, "true"},
		{90 * time.Second, `"1m30s"`},
		{[]string{"a", `b"`}, `["a", "b\""]`},
		{[]string{}, "[]"},
	} {
		if got := TOMLValue(tt.in); got != tt.want {
			t.Errorf("TOMLValue(%#v) = %s, want %s", tt.in, got, tt.want)
		}
	}
}
