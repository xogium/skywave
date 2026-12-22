// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"
)

// assign copies the values of a decoded TOML document into cfg, key by
// key, and returns a problem for every unknown key, every value of the
// wrong type and every missing required key. The problems carry keys but
// no file name or position. It also returns, by array name, the keys the
// file sets in each table of every array of tables.
func assign(cfg *Config, doc map[string]any) ([]Problem, map[string][]map[string]bool) {
	var problems []Problem
	keys := Keys()
	tables := make(map[string]bool)
	known := make(map[string]bool, len(keys))
	root := reflect.ValueOf(cfg).Elem()
	arrays := make(map[string][]Key)
	var arrayOrder []string
	for _, k := range keys {
		if k.Array != "" {
			if _, seen := arrays[k.Array]; !seen {
				arrayOrder = append(arrayOrder, k.Array)
				known[k.Array] = true
				// The tables an array of tables sits in, such as tls
				// for tls.certificate, are known tables too.
				parts := strings.Split(k.Array, ".")
				for i := 1; i < len(parts); i++ {
					tables[strings.Join(parts[:i], ".")] = true
				}
			}
			arrays[k.Array] = append(arrays[k.Array], k)
			continue
		}
		known[k.Path] = true
		parts := strings.Split(k.Path, ".")
		for i := 1; i < len(parts); i++ {
			tables[strings.Join(parts[:i], ".")] = true
		}
		v, ok, p := find(doc, parts)
		if p != nil {
			problems = append(problems, *p)
			continue
		}
		if !ok {
			if k.Required {
				table := strings.Join(parts[:len(parts)-1], ".")
				problems = append(problems, Problem{Key: table, Message: fmt.Sprintf("%s is required, but the file does not set it.", k.Path)})
			}
			continue
		}
		if msg := set(root.FieldByIndex(k.field), v); msg != "" {
			problems = append(problems, Problem{Key: k.Path, Message: fmt.Sprintf("%s must be %s, but %s.", k.Path, k.Type, msg)})
		}
	}
	set := make(map[string][]map[string]bool, len(arrayOrder))
	for _, name := range arrayOrder {
		p, s := assignArray(cfg, root, doc, name, arrays[name])
		problems = append(problems, p...)
		set[name] = s
	}
	problems = append(problems, unknown(doc, nil, known, tables)...)
	return dedupe(problems), set
}

// assignArray fills the slice field for the array of tables called name
// from doc. Each table starts from the array's defaults, taken from cfg as
// assigned so far; problems name the table as name[n], counting from 1.
// It also returns the keys each table sets.
func assignArray(cfg *Config, root reflect.Value, doc map[string]any, name string, keys []Key) ([]Problem, []map[string]bool) {
	v, ok, p := find(doc, strings.Split(name, "."))
	if p != nil {
		return []Problem{*p}, nil
	}
	if !ok {
		return nil, nil
	}
	items, isArray := v.([]any)
	if !isArray {
		return []Problem{{Key: name, Message: fmt.Sprintf("%s must be written as one or more [[%s]] tables, but the file gives %s.", name, name, tomlKind(v))}}, nil
	}
	var setKeys []map[string]bool
	var problems []Problem
	slice := root.FieldByIndex(keys[0].array)
	elems := reflect.MakeSlice(slice.Type(), 0, len(items))
	for i, item := range items {
		label := fmt.Sprintf("%s[%d]", name, i+1)
		table, isTable := item.(map[string]any)
		if !isTable {
			problems = append(problems, Problem{Key: label, Message: fmt.Sprintf("%s must be a table, but the file gives %s.", label, tomlKind(item))})
			continue
		}
		elem := reflect.New(slice.Type().Elem()).Elem()
		elem.Set(reflect.ValueOf(elementDefaults(cfg, name)))
		given := make(map[string]bool, len(table))
		known := make(map[string]bool, len(keys))
		for _, k := range keys {
			key := strings.TrimPrefix(k.Path, name+".")
			known[key] = true
			full := label + "." + key
			v, ok := table[key]
			if !ok {
				if k.Required {
					problems = append(problems, Problem{Key: label, Message: fmt.Sprintf("%s is required, but %s does not set it.", full, label)})
				}
				continue
			}
			given[key] = true
			if msg := set(elem.FieldByIndex(k.field), v); msg != "" {
				problems = append(problems, Problem{Key: full, Message: fmt.Sprintf("%s must be %s, but %s.", full, k.Type, msg)})
			}
		}
		names := make([]string, 0, len(table))
		for key := range table {
			names = append(names, key)
		}
		sort.Strings(names)
		for _, key := range names {
			if !known[key] {
				problems = append(problems, Problem{Key: label + "." + key, Message: fmt.Sprintf("%s.%s is not a known configuration key%s.", label, key, belongs(key, name))})
			}
		}
		elems = reflect.Append(elems, elem)
		setKeys = append(setKeys, given)
	}
	slice.Set(elems)
	return problems, setKeys
}

// find returns the value at parts in doc, whether it is present, and a
// problem if a table on the way holds a non-table value.
func find(doc map[string]any, parts []string) (any, bool, *Problem) {
	cur := doc
	for i, part := range parts {
		v, ok := cur[part]
		if !ok {
			return nil, false, nil
		}
		if i == len(parts)-1 {
			return v, true, nil
		}
		next, ok := v.(map[string]any)
		if !ok {
			path := strings.Join(parts[:i+1], ".")
			return nil, false, &Problem{Key: path, Message: fmt.Sprintf("%s must be a table, but the file gives %s.", path, tomlKind(v))}
		}
		cur = next
	}
	return nil, false, nil
}

// unknown returns a problem for every key in doc, below prefix, that is
// neither a configuration key nor a table containing one.
func unknown(doc map[string]any, prefix []string, known, tables map[string]bool) []Problem {
	names := make([]string, 0, len(doc))
	for name := range doc {
		names = append(names, name)
	}
	sort.Strings(names)
	var problems []Problem
	for _, name := range names {
		parts := append(append([]string{}, prefix...), name)
		path := strings.Join(parts, ".")
		switch {
		case known[path]:
		case tables[path]:
			if sub, ok := doc[name].(map[string]any); ok {
				problems = append(problems, unknown(sub, parts, known, tables)...)
			}
		default:
			problems = append(problems, Problem{Key: path, Message: fmt.Sprintf("%s is not a known configuration key%s.", path, belongs(name, strings.Join(prefix, ".")))})
		}
	}
	return problems
}

// belongs returns the end of a sentence that names the tables which take
// the key called name, when there are any besides the one called table,
// where the file has it.
func belongs(name, table string) string {
	var in []string
	for _, k := range Keys() {
		at := strings.TrimSuffix(k.Path, "."+name)
		if at == k.Path || at == table {
			continue
		}
		if k.Array == at {
			in = append(in, "[["+at+"]]")
		} else {
			in = append(in, "["+at+"]")
		}
	}
	if len(in) == 0 {
		return ""
	}
	return "; " + name + " belongs in " + strings.Join(in, " or ")
}

// set stores v in field, converting it from its decoded TOML form. It
// returns a description of what the file gives when the type is wrong.
func set(field reflect.Value, v any) string {
	switch field.Interface().(type) {
	case Duration:
		s, ok := v.(string)
		if !ok {
			return "the file gives " + tomlKind(v)
		}
		d, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Sprintf("%q is not a duration (write a number followed by a unit, such as \"10s\" or \"500ms\")", s)
		}
		field.Set(reflect.ValueOf(Duration(d)))
	case string:
		s, ok := v.(string)
		if !ok {
			return "the file gives " + tomlKind(v)
		}
		field.SetString(s)
	case bool:
		b, ok := v.(bool)
		if !ok {
			return "the file gives " + tomlKind(v)
		}
		field.SetBool(b)
	case int:
		n, ok := v.(int64)
		if !ok {
			return "the file gives " + tomlKind(v)
		}
		if n < math.MinInt || n > math.MaxInt {
			return fmt.Sprintf("%d is out of range", n)
		}
		field.SetInt(n)
	case []string:
		items, ok := v.([]any)
		if !ok {
			return "the file gives " + tomlKind(v)
		}
		list := make([]string, 0, len(items))
		for i, item := range items {
			s, ok := item.(string)
			if !ok {
				return fmt.Sprintf("item %d of the list is %s", i+1, tomlKind(item))
			}
			list = append(list, s)
		}
		field.Set(reflect.ValueOf(list))
	case map[string]string:
		table, ok := v.(map[string]any)
		if !ok {
			return "the file gives " + tomlKind(v)
		}
		m := make(map[string]string, len(table))
		for _, k := range slices.Sorted(maps.Keys(table)) {
			s, ok := table[k].(string)
			if !ok {
				return fmt.Sprintf("its key %q is %s", k, tomlKind(table[k]))
			}
			m[k] = s
		}
		field.Set(reflect.ValueOf(m))
	default:
		return "the field has an unsupported type " + field.Type().String()
	}
	return ""
}

// tomlKind names the TOML type of a decoded value, with an article.
func tomlKind(v any) string {
	switch v.(type) {
	case string:
		return "a string"
	case int64:
		return "an integer"
	case float64:
		return "a float"
	case bool:
		return "a boolean"
	case []any:
		return "an array"
	case map[string]any:
		return "a table"
	default:
		return "a date or time"
	}
}

// dedupe removes repeated problems for the same key and message.
func dedupe(problems []Problem) []Problem {
	seen := make(map[Problem]bool, len(problems))
	out := problems[:0]
	for _, p := range problems {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}
