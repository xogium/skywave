// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

// MaxFileSize is the largest configuration file Load accepts, in bytes.
const MaxFileSize = 1 << 20

// Load reads the configuration file at path and returns the validated
// configuration. Problems with the file's contents are reported as an
// *Error listing all of them.
func Load(path string) (*Config, error) {
	f, err := os.Open(path) //nolint:gosec // The path is chosen by the operator on the command line.
	if err != nil {
		return nil, fmt.Errorf("could not open the configuration file: %w", err)
	}
	defer f.Close() //nolint:errcheck // Read-only file; a close error cannot lose data.
	data, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("could not read the configuration file %s: %w", path, err)
	}
	if len(data) > MaxFileSize {
		return nil, fmt.Errorf("the configuration file %s is larger than the %d byte limit", path, MaxFileSize)
	}
	return Parse(path, data)
}

// Parse decodes and validates a configuration document. name is used as
// the file name in problems. Keys missing from the document take their
// values from Defaults.
func Parse(name string, data []byte) (*Config, error) {
	cfg := Defaults()
	dec := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, &Error{Problems: decodeProblems(name, err)}
	}
	problems := validate(&cfg)
	if len(problems) > 0 {
		positions := keyPositions(data)
		for i := range problems {
			problems[i].File = name
			if pos, ok := lookup(positions, problems[i].Key); ok {
				problems[i].Line, problems[i].Column = pos.Line, pos.Column
			}
		}
		sortProblems(problems)
		return nil, &Error{Problems: problems}
	}
	return &cfg, nil
}

// decodeProblems converts an error from the TOML decoder into problems.
func decodeProblems(name string, err error) []Problem {
	var strict *toml.StrictMissingError
	if errors.As(err, &strict) {
		problems := make([]Problem, 0, len(strict.Errors))
		for i := range strict.Errors {
			de := &strict.Errors[i]
			line, col := de.Position()
			key := strings.Join(de.Key(), ".")
			problems = append(problems, Problem{
				File: name, Line: line, Column: col, Key: key,
				Message: fmt.Sprintf("%s is not a known configuration key.", key),
			})
		}
		sortProblems(problems)
		return problems
	}
	var de *toml.DecodeError
	if errors.As(err, &de) {
		line, col := de.Position()
		key := strings.Join(de.Key(), ".")
		return []Problem{{File: name, Line: line, Column: col, Key: key, Message: decodeMessage(key, de)}}
	}
	return []Problem{{File: name, Message: fmt.Sprintf("The file could not be decoded: %v.", err)}}
}

// decodeMessage turns a decoder error into a sentence naming the key.
func decodeMessage(key string, de *toml.DecodeError) string {
	msg := strings.TrimPrefix(de.Error(), "toml: ")
	if rest, ok := strings.CutPrefix(msg, "cannot decode TOML "); ok {
		if kind, _, ok := strings.Cut(rest, " "); ok {
			if k, ok := keyByPath(key); ok {
				return fmt.Sprintf("%s must be %s, but the file gives a TOML %s.", key, k.Type, kind)
			}
		}
	}
	msg = strings.TrimSuffix(msg, ".")
	if key == "" {
		return fmt.Sprintf("The file is not valid TOML: %s.", msg)
	}
	return fmt.Sprintf("%s could not be read: %s.", key, msg)
}

// sortProblems orders problems by position; those without one go last.
func sortProblems(problems []Problem) {
	sort.SliceStable(problems, func(i, j int) bool {
		a, b := problems[i], problems[j]
		if (a.Line == 0) != (b.Line == 0) {
			return b.Line == 0
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Column < b.Column
	})
}

// keyPositions maps each dotted key written in a valid TOML document to
// the position where it is written. Keys inside inline tables and arrays
// of tables are not indexed; lookup falls back to their parent key.
func keyPositions(data []byte) map[string]unstable.Position {
	positions := make(map[string]unstable.Position)
	var p unstable.Parser
	p.Reset(data)
	var table []string
	for p.NextExpression() {
		expr := p.Expression()
		switch expr.Kind {
		case unstable.Table, unstable.ArrayTable:
			parts, first := keyParts(expr)
			table = parts
			if first != nil {
				positions[strings.Join(table, ".")] = p.Shape(first.Raw).Start
			}
		case unstable.KeyValue:
			parts, first := keyParts(expr)
			if first != nil {
				full := append(append([]string{}, table...), parts...)
				positions[strings.Join(full, ".")] = p.Shape(first.Raw).Start
			}
		}
	}
	return positions
}

// keyParts returns the parts of an expression's key and its first key node.
func keyParts(expr *unstable.Node) ([]string, *unstable.Node) {
	var parts []string
	var first *unstable.Node
	it := expr.Key()
	for it.Next() {
		n := it.Node()
		if first == nil {
			first = n
		}
		parts = append(parts, string(n.Data))
	}
	return parts, first
}

// lookup finds the position of key, or of its nearest written parent.
func lookup(positions map[string]unstable.Position, key string) (unstable.Position, bool) {
	for key != "" {
		if pos, ok := positions[key]; ok {
			return pos, true
		}
		i := strings.LastIndexByte(key, '.')
		if i < 0 {
			break
		}
		key = key[:i]
	}
	return unstable.Position{}, false
}
