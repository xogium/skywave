// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package qrsvg

import (
	"encoding/xml"
	"fmt"
	"strings"
	"testing"
)

func TestEncode(t *testing.T) {
	uri := "otpauth://totp/Skywave:admin%40example.com?algorithm=SHA1&digits=6&issuer=Skywave&period=30&secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	out, err := Encode(uri, `QR code of the "setup" link <for> the app & more`)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		XMLName xml.Name `xml:"svg"`
		ViewBox string   `xml:"viewBox,attr"`
		Role    string   `xml:"role,attr"`
		Label   string   `xml:"aria-label,attr"`
		Rect    struct {
			Width string `xml:"width,attr"`
			Fill  string `xml:"fill,attr"`
		} `xml:"rect"`
		Path struct {
			D    string `xml:"d,attr"`
			Fill string `xml:"fill,attr"`
		} `xml:"path"`
	}
	if err := xml.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("the SVG is not well-formed XML: %v\n%s", err, out)
	}
	if doc.Role != "img" || doc.Label != `QR code of the "setup" link <for> the app & more` {
		t.Errorf("role %q and label %q", doc.Role, doc.Label)
	}
	// A QR code of version v is 17 + 4v modules wide, plus the quiet
	// zone on both sides.
	var size int
	if _, err := fmt.Sscanf(doc.ViewBox, "0 0 %d %d", &size, &size); err != nil {
		t.Fatalf("viewBox %q: %v", doc.ViewBox, err)
	}
	if modules := size - 2*quietZone; modules < 21 || (modules-17)%4 != 0 {
		t.Errorf("the code is %d modules wide, which is no QR version", modules)
	}
	if doc.Rect.Width != fmt.Sprint(size) {
		t.Errorf("the background is %s wide, want %d", doc.Rect.Width, size)
	}
	if doc.Rect.Fill != "#fff" || doc.Path.Fill != "#000" {
		t.Errorf("the code is %q on %q, want #000 on #fff", doc.Path.Fill, doc.Rect.Fill)
	}
	if strings.Count(doc.Path.D, "M") < 50 {
		t.Errorf("the code has only %d runs of dark modules", strings.Count(doc.Path.D, "M"))
	}
	// The top left finder pattern starts with a run of seven dark
	// modules at the corner inside the quiet zone.
	if want := fmt.Sprintf("M%d %dh7v1h-7z", quietZone, quietZone); !strings.HasPrefix(doc.Path.D, want) {
		t.Errorf("the code does not start with a finder pattern: %.40s", doc.Path.D)
	}
}

func TestEncodeTooLong(t *testing.T) {
	if _, err := Encode(strings.Repeat("x", 5000), "too long"); err == nil {
		t.Error("text longer than any QR code holds was encoded")
	}
}
