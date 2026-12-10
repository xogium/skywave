// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecastxml

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Limits on the documents read, which keep a hostile file from using
// much memory or time.
const (
	// MaxSize is the largest document read, in bytes.
	MaxSize = 1 << 20
	// maxDepth is the deepest nesting of elements.
	maxDepth = 32
	// maxElements is the most elements in one document.
	maxElements = 20000
)

// element is one XML element with what the converter needs of it.
type element struct {
	name     string
	attrs    map[string]string
	text     []byte
	children []*element
	line     int
}

// value returns the trimmed text of e.
func (e *element) value() string { return strings.TrimSpace(string(e.text)) }

// parse reads data as an XML document and returns its root element. It
// keeps element names, attributes, text and line numbers, and refuses
// documents over the limits.
func parse(data []byte) (*element, error) {
	if len(data) > MaxSize {
		return nil, fmt.Errorf("the file is larger than the %d byte limit", MaxSize)
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	// No external entity or character set is ever loaded.
	d.Entity = xml.HTMLEntity
	d.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		switch strings.ToLower(charset) {
		case "utf-8", "us-ascii", "ascii":
			return input, nil
		}
		return nil, fmt.Errorf("the file is in the %s character set; save it as UTF-8", charset)
	}
	var root *element
	var stack []*element
	count := 0
	for {
		line, _ := d.InputPos()
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("the file is not valid XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			count++
			if count > maxElements {
				return nil, fmt.Errorf("the file has more than %d elements", maxElements)
			}
			if len(stack) >= maxDepth {
				return nil, fmt.Errorf("the file nests elements more than %d deep", maxDepth)
			}
			e := &element{name: t.Name.Local, line: line, attrs: make(map[string]string, len(t.Attr))}
			for _, a := range t.Attr {
				e.attrs[a.Name.Local] = a.Value
			}
			switch {
			case len(stack) > 0:
				parent := stack[len(stack)-1]
				parent.children = append(parent.children, e)
			case root != nil:
				return nil, errors.New("the file has more than one root element")
			default:
				root = e
			}
			stack = append(stack, e)
		case xml.EndElement:
			if len(stack) == 0 {
				return nil, errors.New("the file is not valid XML: an element ends that never started")
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) > 0 {
				top := stack[len(stack)-1]
				top.text = append(top.text, t...)
			}
		}
	}
	if root == nil {
		return nil, errors.New("the file holds no XML element")
	}
	return root, nil
}
