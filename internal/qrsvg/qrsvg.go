// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package qrsvg draws QR codes as SVG, to be placed inline in an HTML
// page. The QR encoding itself comes from github.com/boombuler/barcode.
package qrsvg

import (
	"fmt"
	"strings"

	"github.com/boombuler/barcode/qr"
)

// quietZone is the margin around the code, in modules, that QR readers
// need: four modules, as ISO/IEC 18004 asks.
const quietZone = 4

// Encode returns an SVG element showing text as a QR code with error
// correction level M. The element has no size of its own, so a style
// sheet sizes it, and it draws black modules on white, whatever
// the page's colors, since readers need dark modules on light. The
// colors are attributes rather than styles, so that a page whose
// Content-Security-Policy forbids inline styles shows them. It is marked as an image with
// label as its accessible name.
func Encode(text, label string) (string, error) {
	code, err := qr.Encode(text, qr.M, qr.Auto)
	if err != nil {
		return "", fmt.Errorf("the text could not be encoded as a QR code: %w", err)
	}
	n := code.Bounds().Dx()
	size := n + 2*quietZone
	var path strings.Builder
	for y := range n {
		for x := 0; x < n; {
			if !dark(code.At(x, y)) {
				x++
				continue
			}
			start := x
			for x < n && dark(code.At(x, y)) {
				x++
			}
			// One horizontal run of dark modules.
			fmt.Fprintf(&path, "M%d %dh%dv1h-%dz", start+quietZone, y+quietZone, x-start, x-start)
		}
	}
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" role="img" aria-label="%s" shape-rendering="crispEdges">`+
		`<rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="%s"/></svg>`,
		size, size, escape(label), size, size, path.String()), nil
}

// dark reports whether a module of the code is dark.
func dark(c interface{ RGBA() (r, g, b, a uint32) }) bool {
	r, _, _, _ := c.RGBA()
	return r < 0x8000
}

// escape makes s safe inside a double-quoted XML attribute.
func escape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;").Replace(s)
}
