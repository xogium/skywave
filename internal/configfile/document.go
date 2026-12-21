// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package configfile changes a configuration file where it is written:
// one key or table at a time, leaving comments, order and everything
// else in the file as its author wrote them.
package configfile

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"

	"github.com/xogium/skywave/internal/config"
)

// Table names one table of a document: a plain table such as server, or
// the n-th table of an array such as mount.
type Table struct {
	// Name is the dotted name, such as server or server.listener.
	Name string
	// Index counts the tables of an array from 1; it is 0 for a plain
	// table.
	Index int
}

// String returns t as configuration problems name it, such as server or
// mount[2].
func (t Table) String() string {
	if t.Index == 0 {
		return t.Name
	}
	return fmt.Sprintf("%s[%d]", t.Name, t.Index)
}

// Document is a TOML document being edited. Its text is always valid
// TOML: an edit that cannot be made leaves it as it was.
type Document struct {
	data []byte
	tree map[string]any
}

// Parse returns data as a Document. It checks only that data is TOML,
// not that it is a configuration Skywave accepts.
func Parse(data []byte) (*Document, error) {
	tree, err := decode(data)
	if err != nil {
		return nil, err
	}
	return &Document{data: bytes.Clone(data), tree: tree}, nil
}

// decode returns the values data holds.
func decode(data []byte) (map[string]any, error) {
	if err := config.CheckByteOrderMark(data); err != nil {
		return nil, fmt.Errorf("the document is not valid TOML: %w", err)
	}
	tree := make(map[string]any)
	if err := toml.Unmarshal(data, &tree); err != nil {
		return nil, fmt.Errorf("the document is not valid TOML: %w", err)
	}
	return tree, nil
}

// Bytes returns the document's text.
func (d *Document) Bytes() []byte { return bytes.Clone(d.data) }

// Count returns how many tables the array called name has.
func (d *Document) Count(name string) int {
	v, _ := descend(d.tree, strings.Split(name, "."))
	list, _ := v.([]any)
	return len(list)
}

// Get returns the value the document gives key in t, as go-toml decodes
// it, or reports false when it gives none.
func (d *Document) Get(t Table, key string) (any, bool) {
	table, ok := tableIn(d.tree, t)
	if !ok {
		return nil, false
	}
	v, ok := table[key]
	return v, ok
}

// Set gives key in t the value v, a string, an int, a bool or a
// []string. A key already there keeps its place and any comment beside
// it; a new one goes after the last key of its table, which is added at
// the end of the document when there is none.
func (d *Document) Set(t Table, key string, v any) error {
	text := config.TOMLValue(v)
	value, err := decode([]byte("v = " + text))
	if err != nil {
		return fmt.Errorf("could not write a value for %s.%s: %w", t, key, err)
	}
	want := cloneTable(d.tree)
	table, err := makeTable(want, t)
	if err != nil {
		return err
	}
	table[key] = value["v"]

	o, err := scan(d.data)
	if err != nil {
		return err
	}
	if err := o.reachable(t, key); err != nil {
		return err
	}
	if e := o.find(t.String() + "." + key); e != nil {
		return d.replace(want, e.valueStart, e.end, text)
	}
	line := key + " = " + text + o.newline
	if s := o.section(t.String()); s != nil {
		at := s.headerEnd
		if n := len(s.entries); n > 0 {
			at = s.entries[n-1].lineEnd
		}
		return d.insert(want, at, line, o.newline)
	}
	// A table without a header of its own may be spelled out in dotted
	// keys, and TOML then allows no header for it.
	if s, e := o.lastBelow(t.String()); e != nil {
		prefix := strings.TrimPrefix(t.String()+".", s.prefix())
		return d.insert(want, e.lineEnd, prefix+line, o.newline)
	}
	gap := ""
	if len(d.data) > 0 {
		gap = o.newline
	}
	return d.insert(want, len(d.data), gap+"["+t.Name+"]"+o.newline+line, o.newline)
}

// Unset removes key from t, with the line or lines it is on. A document
// that does not give the key is left as it is.
func (d *Document) Unset(t Table, key string) error {
	if _, ok := d.Get(t, key); !ok {
		return nil
	}
	want := cloneTable(d.tree)
	table, _ := tableIn(want, t)
	delete(table, key)
	o, err := scan(d.data)
	if err != nil {
		return err
	}
	if err := o.reachable(t, key); err != nil {
		return err
	}
	e := o.find(t.String() + "." + key)
	if e == nil {
		return unreachable(t.String() + "." + key)
	}
	return d.replace(want, e.lineStart, e.lineEnd, "")
}

// Add appends an empty table to the array called name and returns it.
// It goes after the array's last table, or at the end of the document.
func (d *Document) Add(name string) (Table, error) {
	t := Table{Name: name, Index: d.Count(name) + 1}
	want := cloneTable(d.tree)
	if err := appendTable(want, name); err != nil {
		return Table{}, err
	}
	o, err := scan(d.data)
	if err != nil {
		return Table{}, err
	}
	if err := o.reachable(Table{Name: name}, ""); err != nil {
		return Table{}, err
	}
	at := len(d.data)
	if t.Index > 1 {
		last := Table{Name: name, Index: t.Index - 1}.String()
		for i, s := range o.sections {
			if (s.name == last || strings.HasPrefix(s.name, last+".")) && i+1 < len(o.sections) {
				at = o.sections[i+1].start
			} else if s.name == last || strings.HasPrefix(s.name, last+".") {
				at = len(d.data)
			}
		}
	}
	text := "[[" + name + "]]" + o.newline
	if at > 0 {
		text = o.newline + text
	}
	if at < len(d.data) {
		text += o.newline
		if before := d.data[:at]; bytes.HasSuffix(before, []byte("\n\n")) || bytes.HasSuffix(before, []byte("\n\r\n")) {
			text = strings.TrimPrefix(text, o.newline) // The blank line is there.
		}
	}
	return t, d.insert(want, at, text, o.newline)
}

// Remove removes the table t of an array, with its tables below it, the
// comment lines directly above its header and those directly below its
// last key. Comments that blank lines set apart from it stay.
func (d *Document) Remove(t Table) error {
	want := cloneTable(d.tree)
	if err := removeTable(want, t); err != nil {
		return err
	}
	o, err := scan(d.data)
	if err != nil {
		return err
	}
	name := t.String()
	out := bytes.Clone(d.data)
	found := false
	for i, s := range slices.Backward(o.sections) {
		if s.name != name && !strings.HasPrefix(s.name, name+".") {
			continue
		}
		found = true
		end := len(d.data)
		if i+1 < len(o.sections) {
			end = o.sections[i+1].start
		}
		below := i+1 < len(o.sections) && (o.sections[i+1].name == name || strings.HasPrefix(o.sections[i+1].name, name+"."))
		if !below {
			end = d.freeComments(s, end)
		}
		out = slices.Delete(out, s.start, end)
	}
	if !found {
		return unreachable(name)
	}
	return d.commit(want, out)
}

// freeComments returns where the first comment after s starts that a
// blank line sets apart from it, or end, where the next section starts,
// when there is none.
func (d *Document) freeComments(s *section, end int) int {
	at := s.headerEnd
	if n := len(s.entries); n > 0 {
		at = s.entries[n-1].lineEnd
	}
	apart := false
	for at < end {
		line, _, _ := bytes.Cut(d.data[at:end], []byte("\n"))
		blank := len(bytes.TrimSpace(line)) == 0
		if apart && !blank {
			return at
		}
		apart = apart || blank
		at += len(line) + 1
	}
	return end
}

// replace puts text in place of the bytes from start to end.
func (d *Document) replace(want map[string]any, start, end int, text string) error {
	out := slices.Concat(d.data[:start], []byte(text), d.data[end:])
	return d.commit(want, out)
}

// insert puts text at offset at, the start of a line, or the end of a
// document whose last line may lack its line ending.
func (d *Document) insert(want map[string]any, at int, text, newline string) error {
	if at > 0 && d.data[at-1] != '\n' {
		text = newline + text
	}
	return d.replace(want, at, at, text)
}

// commit makes out the document's text if it holds exactly the values
// want. This catches any way of writing TOML that the edits above do not
// foresee before it can change something else.
func (d *Document) commit(want map[string]any, out []byte) error {
	got, err := decode(out)
	if err != nil {
		return fmt.Errorf("the change cannot be made in the file as it is written, so it has to be made by hand: %w", err)
	}
	if !reflect.DeepEqual(withoutEmpty(got), withoutEmpty(want)) {
		return errors.New("the change cannot be made in the file as it is written without changing other settings, so it has to be made by hand")
	}
	d.data, d.tree = out, got
	return nil
}

// unreachable says that name is written in a way that cannot be edited.
func unreachable(name string) error {
	return fmt.Errorf("%s is written inside an inline table or array, which can only be changed by hand", name)
}

// outline is where the parts of a document are.
type outline struct {
	sections []*section
	newline  string
}

// section is a table header and the keys after it, or, as the first
// section, the keys before any header.
type section struct {
	// name is the table's name, as Table.String gives it; tables below
	// one of an array, such as event_webhook[1].headers, include the
	// index. It is empty for the first section.
	name string
	// start is where the header's line starts, or the comment lines
	// directly above it, and headerEnd where the line after it does.
	start, headerEnd int
	entries          []*entry
}

// prefix returns what the full names of the section's keys start with.
func (s *section) prefix() string {
	if s.name == "" {
		return ""
	}
	return s.name + "."
}

// entry is one key and its value.
type entry struct {
	// name is the key's full name, starting with its section's.
	name string
	// lineStart and lineEnd bound the lines it is on, with their line
	// ending; valueStart and end bound the value.
	lineStart, valueStart, end, lineEnd int
}

// scan finds the parts of data, which must be valid TOML.
func scan(data []byte) (*outline, error) {
	o := &outline{newline: "\n"}
	if bytes.Contains(data, []byte("\r\n")) {
		o.newline = "\r\n"
	}
	cur := &section{}
	o.sections = append(o.sections, cur)
	counts := make(map[string]int)
	var p unstable.Parser
	p.Reset(data)
	for p.NextExpression() {
		expr := p.Expression()
		var parts []string
		keyStart, keyEnd := -1, 0
		for it := expr.Key(); it.Next(); {
			n := it.Node()
			if keyStart < 0 {
				keyStart = int(n.Raw.Offset)
			}
			keyEnd = int(n.Raw.Offset + n.Raw.Length)
			parts = append(parts, string(n.Data))
		}
		if keyStart < 0 {
			return nil, errors.New("the document has a table or key without a name")
		}
		switch expr.Kind {
		case unstable.KeyValue:
			end := int(expr.Raw.Offset + expr.Raw.Length)
			cur.entries = append(cur.entries, &entry{
				name:      cur.prefix() + strings.Join(parts, "."),
				lineStart: lineStart(data, keyStart), valueStart: valueStart(data, keyEnd),
				end: trimSpaceEnd(data, keyStart, end), lineEnd: lineEnd(data, end),
			})
		case unstable.Table, unstable.ArrayTable:
			name := ""
			for i, part := range parts {
				name += part
				last := i == len(parts)-1
				if last && expr.Kind == unstable.ArrayTable {
					counts[name]++
				}
				if n := counts[name]; n > 0 {
					name = fmt.Sprintf("%s[%d]", name, n)
				}
				if !last {
					name += "."
				}
			}
			start := lineStart(data, keyStart)
			cur = &section{name: name, start: commentsAbove(data, start), headerEnd: lineEnd(data, keyEnd)}
			o.sections = append(o.sections, cur)
		}
	}
	if err := p.Error(); err != nil {
		return nil, fmt.Errorf("the document is not valid TOML: %w", err)
	}
	return o, nil
}

// section returns the section called name, or nil.
func (o *outline) section(name string) *section {
	for _, s := range o.sections[1:] {
		if s.name == name {
			return s
		}
	}
	return nil
}

// find returns the entry whose full name is name, or nil.
func (o *outline) find(name string) *entry {
	for _, s := range o.sections {
		for _, e := range s.entries {
			if e.name == name {
				return e
			}
		}
	}
	return nil
}

// lastBelow returns the last entry of a section above the table called
// name that is in that table, and its section, or nil.
func (o *outline) lastBelow(name string) (in *section, last *entry) {
	for _, s := range o.sections {
		for _, e := range s.entries {
			if strings.HasPrefix(e.name, name+".") && strings.HasPrefix(name+".", s.prefix()) {
				in, last = s, e
			}
		}
	}
	return in, last
}

// reachable returns an error when t, or a table it is in, is written as
// the value of a key, where its own keys cannot be edited.
func (o *outline) reachable(t Table, key string) error {
	full := t.Name
	if key != "" {
		full = t.String() + "." + key
	}
	for _, s := range o.sections {
		for _, e := range s.entries {
			if key == "" && e.name == full || strings.HasPrefix(full, e.name+".") || strings.HasPrefix(full, e.name+"[") {
				return unreachable(t.String())
			}
		}
	}
	return nil
}

// lineStart returns where the line that holds offset at starts.
func lineStart(data []byte, at int) int {
	return bytes.LastIndexByte(data[:at], '\n') + 1
}

// lineEnd returns where the line after the one that holds at starts.
func lineEnd(data []byte, at int) int {
	if i := bytes.IndexByte(data[at:], '\n'); i >= 0 {
		return at + i + 1
	}
	return len(data)
}

// valueStart returns where the value after a key that ends at keyEnd
// starts.
func valueStart(data []byte, keyEnd int) int {
	at := keyEnd + bytes.IndexByte(data[keyEnd:], '=') + 1
	for at < len(data) && (data[at] == ' ' || data[at] == '\t') {
		at++
	}
	return at
}

// trimSpaceEnd returns end without the spaces before it.
func trimSpaceEnd(data []byte, start, end int) int {
	return start + len(bytes.TrimRight(data[start:end], " \t"))
}

// commentsAbove returns where the comment lines directly above the line
// at start begin, or start when there are none.
func commentsAbove(data []byte, start int) int {
	for start > 0 {
		prev := lineStart(data, start-1)
		if !bytes.HasPrefix(bytes.TrimLeft(data[prev:start], " \t"), []byte("#")) {
			break
		}
		start = prev
	}
	return start
}

// descend returns the value at parts in tree.
func descend(tree map[string]any, parts []string) (any, bool) {
	var v any = tree
	for _, part := range parts {
		table, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = table[part]; !ok {
			return nil, false
		}
	}
	return v, true
}

// tableIn returns the table t of tree.
func tableIn(tree map[string]any, t Table) (map[string]any, bool) {
	v, ok := descend(tree, strings.Split(t.Name, "."))
	if !ok {
		return nil, false
	}
	if t.Index > 0 {
		list, ok := v.([]any)
		if !ok || t.Index > len(list) {
			return nil, false
		}
		v = list[t.Index-1]
	}
	table, ok := v.(map[string]any)
	return table, ok
}

// makeTable is tableIn, adding a plain table that is not there.
func makeTable(tree map[string]any, t Table) (map[string]any, error) {
	if t.Index > 0 {
		table, ok := tableIn(tree, t)
		if !ok {
			return nil, fmt.Errorf("the file has no table %s", t)
		}
		return table, nil
	}
	return makePlain(tree, strings.Split(t.Name, "."))
}

// makePlain returns the table at parts in tree, adding those missing.
func makePlain(tree map[string]any, parts []string) (map[string]any, error) {
	for i, part := range parts {
		v, ok := tree[part]
		if !ok {
			v = make(map[string]any)
			tree[part] = v
		}
		next, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s is not a table in the file", strings.Join(parts[:i+1], "."))
		}
		tree = next
	}
	return tree, nil
}

// appendTable adds an empty table to the array called name in tree.
func appendTable(tree map[string]any, name string) error {
	parts := strings.Split(name, ".")
	parent, err := makePlain(tree, parts[:len(parts)-1])
	if err != nil {
		return err
	}
	last := parts[len(parts)-1]
	list, ok := parent[last].([]any)
	if _, there := parent[last]; there && !ok {
		return fmt.Errorf("%s is not an array of tables in the file", name)
	}
	parent[last] = append(list, make(map[string]any))
	return nil
}

// removeTable removes t from its array in tree, and the array with its
// last table. A table that only held the array is gone with it.
func removeTable(tree map[string]any, t Table) error {
	if _, ok := tableIn(tree, t); !ok || t.Index == 0 {
		return fmt.Errorf("the file has no table %s", t)
	}
	parts := strings.Split(t.Name, ".")
	v, _ := descend(tree, parts)
	list, _ := v.([]any)
	parent, err := makePlain(tree, parts[:len(parts)-1])
	if err != nil {
		return err
	}
	list = slices.Delete(slices.Clone(list), t.Index-1, t.Index)
	if len(list) > 0 {
		parent[parts[len(parts)-1]] = list
		return nil
	}
	delete(parent, parts[len(parts)-1])
	return nil
}

// withoutEmpty returns a copy of tree without its empty plain tables,
// which mean the same as no table.
func withoutEmpty(tree map[string]any) map[string]any {
	out := make(map[string]any, len(tree))
	for k, v := range tree {
		switch v := v.(type) {
		case map[string]any:
			if sub := withoutEmpty(v); len(sub) > 0 {
				out[k] = sub
			}
		case []any:
			list := make([]any, len(v))
			for i, item := range v {
				if table, ok := item.(map[string]any); ok {
					item = withoutEmpty(table)
				}
				list[i] = item
			}
			out[k] = list
		default:
			out[k] = v
		}
	}
	return out
}

// cloneTable returns a copy of tree that shares no table or array.
func cloneTable(tree map[string]any) map[string]any {
	out := maps.Clone(tree)
	for k, v := range out {
		out[k] = cloneValue(v)
	}
	return out
}

// cloneValue returns a copy of v that shares no table or array.
func cloneValue(v any) any {
	switch v := v.(type) {
	case map[string]any:
		return cloneTable(v)
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = cloneValue(v[i])
		}
		return out
	}
	return v
}
