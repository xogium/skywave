// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastcompat

import (
	"encoding/xml"
	"net/http"
)

// iceresponse is the XML body Icecast-compatible administration tools
// expect from an action: a sentence and 1 for success or 0 for failure.
type iceresponse struct {
	XMLName xml.Name `xml:"iceresponse"`
	Message string   `xml:"message"`
	Return  int      `xml:"return"`
}

// respond answers with status and an iceresponse holding message, whose
// return is 1 for status 200 and 0 otherwise.
func respond(w http.ResponseWriter, status int, message string) {
	ret := 0
	if status == http.StatusOK {
		ret = 1
	}
	writeXML(w, status, iceresponse{Message: message, Return: ret})
}

// writeXML answers with status and v encoded as an XML document.
func writeXML(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "text/xml; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	// The client may already be gone; nothing to do about write errors.
	_, _ = w.Write([]byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n"))
	_ = xml.NewEncoder(w).Encode(v)
}
