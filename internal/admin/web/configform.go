// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xogium/skywave/internal/config"
	"github.com/xogium/skywave/internal/configfile"
)

// Suffixes of the form fields that go with a password's.
const (
	// hashSuffix names the hidden field that carries the hash of a new
	// password from the form to the page that asks before saving.
	hashSuffix = ".hash"
	// clearSuffix names the checkbox that removes a mount's own password.
	clearSuffix = ".clear"
	// againSuffix names the field where a new password is typed a
	// second time, so that a typing mistake is caught before it locks
	// the sources out.
	againSuffix = ".again"
)

// formField is one setting on a form.
type formField struct {
	// ID is the input's id, and Name its name, the key's path.
	ID, Name string
	Label    string
	Hint     string
	// Kind picks the input: text, number, list, select or password.
	Kind    string
	Value   string
	Options []formOption
	// Required says that the setting has no default.
	Required bool
	// Clear is set for a password that can be removed, and Cleared when
	// the box to do so is checked.
	Clear, Cleared bool
	// Hash is the hash of a new password given before, which the form
	// keeps, since it does not show the password again.
	Hash string
	// Error is the problem with the value sent, or empty.
	Error string
}

// formOption is one choice of a select.
type formOption struct {
	Value, Label string
	Selected     bool
}

// formGroup is a heading with its settings.
type formGroup struct {
	ID, Title string
	Fields    []formField
}

// configEdit is one set of changes to one table of the configuration.
type configEdit struct {
	doc   *configfile.Document
	cfg   *config.Config
	table configTable
	// index is the table's place in its array, from 1, or 0.
	index int
	keys  []shownKey
	// hash returns the hash of a new password.
	hash func(string) (string, error)
}

// at returns the table of the document that holds k.
func (e *configEdit) at(k shownKey) configfile.Table {
	return configfile.Table{Name: k.table, Index: e.index}
}

// current returns the text of k's value in the file, empty when the file
// does not set it, as the form shows it.
func (e *configEdit) current(k shownKey) string {
	v, ok := e.doc.Get(e.at(k), k.name)
	if !ok {
		return ""
	}
	return valueText(v)
}

// emptied reports whether the file gives k an empty value, which is not
// the same as leaving it out: it replaces the setting for every mount, or
// the default, by nothing.
func (e *configEdit) emptied(k shownKey) bool {
	v, ok := e.doc.Get(e.at(k), k.name)
	return ok && valueText(v) == ""
}

// valueText returns a decoded TOML value as a form shows it: a list has
// one item on each line.
func valueText(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case []any:
		items := make([]string, len(v))
		for i := range v {
			items[i] = valueText(v[i])
		}
		return strings.Join(items, "\n")
	}
	return fmt.Sprint(v)
}

// leftOutText returns, for a sentence, the value k has when the file
// does not set it.
func (e *configEdit) leftOutText(k shownKey) string {
	switch v := k.LeftOut(e.cfg).(type) {
	case config.Duration:
		return durationText(v)
	case bool:
		return yesNo(v)
	case []string:
		if len(v) > 0 {
			return strings.Join(v, ", ")
		}
	case string:
		if v != "" {
			return v
		}
	case int:
		return strconv.Itoa(v)
	}
	return "none"
}

// durationText returns d as the configuration writes it, without units
// that are zero: 6h rather than 6h0m0s.
func durationText(d config.Duration) string {
	s := d.Std().String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// yesNo returns b as a word.
func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// secret reports whether k holds the hash of a password, which a form
// asks for instead.
func secret(k shownKey) bool { return strings.HasSuffix(k.name, "password_hash") }

// sent returns the text the form values give for k, in the form that
// current gives the file's. A setting that form does not have is as the
// file gives it.
func (e *configEdit) sent(k shownKey, form url.Values) string {
	if !form.Has(k.Path) {
		return e.current(k)
	}
	v := strings.TrimSpace(strings.ReplaceAll(form.Get(k.Path), "\r\n", "\n"))
	if k.Kind != config.KindList {
		return v
	}
	var items []string
	for line := range strings.SplitSeq(v, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			items = append(items, line)
		}
	}
	return strings.Join(items, "\n")
}

// groups returns the form: with the file's values when form is nil, and
// otherwise with those sent and the problems found with them, by key.
func (e *configEdit) groups(form url.Values, problems map[string]string) []formGroup {
	var out []formGroup
	for _, k := range e.keys {
		f := formField{ID: "c-" + strings.ReplaceAll(k.Path, ".", "-"), Name: k.Path, Label: k.label, Required: k.Required && !secret(k), Error: problems[k.Path]}
		f.Value = e.current(k)
		set := f.Value != ""
		if form != nil {
			f.Value = e.sent(k, form)
		}
		left := e.leftOutText(k)
		switch {
		case secret(k):
			f.Kind, f.Value = "password", ""
			f.Hash = form.Get(k.Path + hashSuffix)
			f.Hint = k.hint + " Leave it empty to keep the password as it is."
			if k.Inherits != "" {
				if set {
					f.Clear = true
					f.Cleared = form.Get(k.Path+clearSuffix) == "yes"
				} else {
					f.Hint = k.hint + " Leave it empty to keep using the password for every mount."
				}
			}
			if f.Hash != "" {
				f.Hint = k.hint + " The new password you typed before is kept. Leave this empty to use it, or type another."
			}
		case k.Kind == config.KindBool || len(k.options) > 0:
			f.Kind, f.Hint = "select", k.hint
			f.Options = options(k, f.Value, left)
		default:
			f.Kind = map[config.Kind]string{config.KindInt: "number", config.KindList: "list"}[k.Kind]
			if f.Kind == "" {
				f.Kind = "text"
			}
			f.Hint = fieldHint(k, left, e.emptied(k))
		}
		if n := len(out); n == 0 || out[n-1].Title != k.group {
			out = append(out, formGroup{Title: k.group})
		}
		g := &out[len(out)-1]
		g.Fields = append(g.Fields, f)
	}
	return mergeGroups(out)
}

// mergeGroups puts groups with the same title together, where the first
// one is, and gives each its id.
func mergeGroups(in []formGroup) []formGroup {
	var out []formGroup
	place := make(map[string]int)
	for _, g := range in {
		i, ok := place[g.Title]
		if !ok {
			i = len(out)
			place[g.Title] = i
			out = append(out, formGroup{ID: "g-" + strconv.Itoa(i+1), Title: g.Title})
		}
		out[i].Fields = append(out[i].Fields, g.Fields...)
	}
	return out
}

// fieldHint returns k's hint with what leaving the field empty gives.
// emptied is set when the file gives it an empty value.
func fieldHint(k shownKey, left string, emptied bool) string {
	hint := k.hint
	if k.Kind == config.KindList {
		hint += " Write one on each line."
	}
	switch {
	case k.Required:
	case emptied && k.Inherits != "":
		hint += " The file sets this to nothing for this mount, so the setting for every mount does not apply to it: " + left + ". Leave it empty to keep it so; to use the setting for every mount again, remove the line from the file."
	case emptied && left != "none":
		hint += " The file sets this to nothing, so the default does not apply: " + left + "."
	case k.Inherits != "":
		hint += " Leave it empty to use the setting for every mount: " + left + "."
	case left != "none":
		hint += " Leave it empty for the default: " + left + "."
	}
	return strings.TrimSpace(hint)
}

// options returns the choices of a setting whose value is now value.
func options(k shownKey, value, left string) []formOption {
	first := "Default: " + left
	if k.Inherits != "" {
		first = "As for every mount: " + left
	}
	out := []formOption{{Value: "", Label: first, Selected: value == ""}}
	values, labels := k.options, k.options
	if k.Kind == config.KindBool {
		values, labels = []string{"true", "false"}, []string{"yes", "no"}
	}
	for i, v := range values {
		out = append(out, formOption{Value: v, Label: labels[i], Selected: v == value})
	}
	return out
}

// configChange is one changed setting, in a sentence.
type configChange struct {
	// Key is the key's path, and Text says what becomes of it.
	Key, Text string
}

// apply puts what form changes into the document. A setting whose text
// is the one the file gives is left exactly as it is written. It returns
// the changes, and the problems with values that cannot be read, by key.
// New passwords are replaced in form by their hashes.
func (e *configEdit) apply(form url.Values) (changes []configChange, problems map[string]string, err error) {
	problems = make(map[string]string)
	for _, k := range e.keys {
		var change configChange
		var problem string
		if secret(k) {
			change, problem, err = e.applyPassword(k, form)
		} else {
			change, problem, err = e.applyValue(k, e.sent(k, form))
		}
		switch {
		case err != nil:
			return nil, nil, err
		case problem != "":
			problems[k.Path] = problem
		case change.Key != "":
			changes = append(changes, change)
		}
	}
	return changes, problems, nil
}

// applyValue gives k the value written as text, if it differs from the
// file's.
func (e *configEdit) applyValue(k shownKey, text string) (configChange, string, error) {
	old := e.current(k)
	if text == old {
		return configChange{}, "", nil
	}
	if !utf8.ValidString(text) {
		return configChange{}, "This is not valid UTF-8 text.", nil
	}
	if text == "" {
		if err := e.doc.Unset(e.at(k), k.name); err != nil {
			return configChange{}, "", err
		}
		return configChange{k.Path, fmt.Sprintf("%s: %s is removed, which leaves %s.", k.label, phrase(k, old), phrase(k, e.leftOutText(k)))}, "", nil
	}
	var v any = text
	switch k.Kind {
	case config.KindInt:
		n, err := strconv.Atoi(text)
		if err != nil {
			return configChange{}, "This must be a whole number, written without spaces or commas.", nil //nolint:nilerr // The problem goes to the form.
		}
		v = n
	case config.KindBool:
		v = text == "true"
	case config.KindList:
		v = strings.Split(text, "\n")
	}
	if err := e.doc.Set(e.at(k), k.name, v); err != nil {
		return configChange{}, "", err
	}
	if old == "" {
		return configChange{k.Path, fmt.Sprintf("%s: set to %s.", k.label, phrase(k, text))}, "", nil
	}
	return configChange{k.Path, fmt.Sprintf("%s: changed from %s to %s.", k.label, phrase(k, old), phrase(k, text))}, "", nil
}

// phrase returns a value's text as a sentence gives it.
func phrase(k shownKey, text string) string {
	if k.Kind == config.KindBool {
		switch text {
		case "true":
			return "yes"
		case "false":
			return "no"
		}
	}
	return strings.ReplaceAll(text, "\n", ", ")
}

// applyPassword gives k the hash of the new password in form, or the
// hash made of it before, or removes it when the form asks for that.
func (e *configEdit) applyPassword(k shownKey, form url.Values) (configChange, string, error) {
	hash := form.Get(k.Path + hashSuffix)
	if password := form.Get(k.Path); password != "" {
		again := form.Get(k.Path + againSuffix)
		form.Del(k.Path + againSuffix)
		if again != password {
			form.Del(k.Path)
			return configChange{}, "The two new passwords you typed differ. Type the new password twice.", nil
		}
		var err error
		if hash, err = e.hash(password); err != nil {
			return configChange{}, "", err
		}
		form.Del(k.Path)
		form.Set(k.Path+hashSuffix, hash)
	}
	_, set := e.doc.Get(e.at(k), k.name)
	switch {
	case hash != "":
		if err := e.doc.Set(e.at(k), k.name, hash); err != nil {
			return configChange{}, "", err
		}
		return configChange{k.Path, "The source password is changed."}, "", nil
	case k.Inherits != "" && set && form.Get(k.Path+clearSuffix) == "yes":
		if err := e.doc.Unset(e.at(k), k.name); err != nil {
			return configChange{}, "", err
		}
		return configChange{k.Path, "The mount's own source password is removed, which leaves the one for every mount."}, "", nil
	}
	return configChange{}, "", nil
}

// sortProblems splits the problems found with the changed document into
// those of one field, by key, and the rest.
func (e *configEdit) sortProblems(found []config.Problem) (byKey map[string]string, rest []string) {
	byKey = make(map[string]string)
	for _, p := range found {
		mine := false
		for _, k := range e.keys {
			if p.Key == e.at(k).String()+"."+k.name && byKey[k.Path] == "" {
				byKey[k.Path], mine = p.Message, true
				break
			}
		}
		if !mine {
			rest = append(rest, p.Message)
		}
	}
	return byKey, rest
}

// name returns what the pages call the table, such as "/live", or an
// empty string for a plain table or one without a name yet.
func (e *configEdit) name() string {
	if e.index == 0 {
		return ""
	}
	v, _ := e.doc.Get(configfile.Table{Name: e.table.name, Index: e.index}, e.table.label)
	s, _ := v.(string)
	return s
}
