// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package meta

import (
	"testing"

	"github.com/xogium/skywave/internal/codec"
)

func TestFromTagsYear(t *testing.T) {
	for date, want := range map[string]string{"1997-05-20": "1997", "2001": "2001", "97": "", "c. 1997": "", "": ""} {
		b, err := FromTags(codec.Tags{Title: "T", Date: date})
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, f := range b.Fields() {
			if f.Name == "year" {
				got = f.Value
			}
		}
		if got != want {
			t.Errorf("DATE=%q gave year %q, want %q", date, got, want)
		}
	}
}
