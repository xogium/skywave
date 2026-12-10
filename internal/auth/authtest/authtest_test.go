// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package authtest

import (
	"testing"

	"github.com/xogium/skywave/internal/auth"
)

func TestHashVerifies(t *testing.T) {
	h, err := auth.ParseHash(Hash(t, "secret"))
	if err != nil {
		t.Fatal(err)
	}
	if !h.Verify([]byte("secret")) || h.Verify([]byte("other")) {
		t.Error("the hash does not match exactly its password")
	}
}
