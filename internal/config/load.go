// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
	return ParseFile(path, data)
}

// ParseFile is Parse for a document that is, or is about to become, the
// contents of the file at path: the relative names of files in it are
// resolved against that file's directory, as Load does.
func ParseFile(path string, data []byte) (*Config, error) {
	cfg, err := Parse(path, data)
	if err != nil {
		return nil, err
	}
	cfg.resolveFiles(filepath.Dir(path))
	return cfg, nil
}

// Parse decodes and validates a configuration document. name is used as
// the file name in problems. Keys missing from the document take their
// values from Defaults. A syntax error stops decoding; otherwise every
// unknown key, wrongly typed value and invalid value is reported.
func Parse(name string, data []byte) (*Config, error) {
	if err := CheckByteOrderMark(data); err != nil {
		return nil, &Error{Problems: []Problem{{File: name, Line: 1, Column: 1, Message: "The file is not valid TOML: " + err.Error() + "."}}}
	}
	var doc map[string]any
	if err := toml.Unmarshal(data, &doc); err != nil {
		return nil, &Error{Problems: decodeProblems(name, err)}
	}
	cfg := Defaults()
	problems, set := assign(&cfg, doc)
	// Values that failed to assign keep their valid defaults, so
	// validation adds no spurious problems for them.
	problems = append(problems, validate(&cfg, set["mount"])...)
	if len(problems) == 0 {
		return &cfg, nil
	}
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

// CheckByteOrderMark returns an error when data begins with a byte order
// mark, which TOML does not allow and which no editor shows.
func CheckByteOrderMark(data []byte) error {
	if bytes.HasPrefix(data, []byte("\uFEFF")) {
		return errors.New("it begins with a byte order mark, an invisible character that some editors add; save it as UTF-8 without a byte order mark")
	}
	return nil
}

// decodeProblems converts a TOML syntax error into problems.
func decodeProblems(name string, err error) []Problem {
	var de *toml.DecodeError
	if errors.As(err, &de) {
		line, col := de.Position()
		msg := strings.TrimSuffix(strings.TrimPrefix(de.Error(), "toml: "), ".")
		return []Problem{{File: name, Line: line, Column: col, Message: fmt.Sprintf("The file is not valid TOML: %s.", msg)}}
	}
	return []Problem{{File: name, Message: fmt.Sprintf("The file could not be decoded: %v.", err)}}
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
	counts := make(map[string]int)
	for p.NextExpression() {
		expr := p.Expression()
		switch expr.Kind {
		case unstable.Table, unstable.ArrayTable:
			parts, first := keyParts(expr)
			table = parts
			if expr.Kind == unstable.ArrayTable && len(parts) > 0 {
				// Name the n-th [[name]] table name[n], as problems do.
				path := strings.Join(parts, ".")
				counts[path]++
				table = []string{fmt.Sprintf("%s[%d]", path, counts[path])}
				if _, seen := positions[path]; !seen && first != nil {
					positions[path] = p.Shape(first.Raw).Start
				}
			}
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

// lookup finds the position of key, or of its nearest written parent. A
// table of an array that has no position of its own, such as one written
// inline, falls back to the array's key.
func lookup(positions map[string]unstable.Position, key string) (unstable.Position, bool) {
	for key != "" {
		if pos, ok := positions[key]; ok {
			return pos, true
		}
		if i := strings.LastIndexByte(key, '.'); i >= 0 {
			key = key[:i]
			continue
		}
		if i := strings.IndexByte(key, '['); i >= 0 {
			key = key[:i]
			continue
		}
		break
	}
	return unstable.Position{}, false
}
