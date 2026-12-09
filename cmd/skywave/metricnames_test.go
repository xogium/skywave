// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// metricName is the form of the name of a metric Skywave exposes.
var metricName = regexp.MustCompile(`skywave_[a-z0-9_]*[a-z0-9]`)

// codeMetrics returns every string literal in the Go files under root,
// tests left out, that is a whole metric name, with where it is.
func codeMetrics(t *testing.T, root string) map[string]string {
	t.Helper()
	found := map[string]string{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err == nil && s != "" && metricName.FindString(s) == s {
				found[s] = fset.Position(lit.Pos()).String()
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// TestMetricsDocumented checks that every metric name in the code is
// described in the GET /metrics section of docs/monitoring.md, and that
// the section describes no metric the code does not write.
func TestMetricsDocumented(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join(repoRoot, "docs", "monitoring.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(doc)
	start := strings.Index(text, "\n## GET /metrics\n")
	if start < 0 {
		t.Fatal("docs/monitoring.md has no section ## GET /metrics")
	}
	section := text[start+1:]
	if end := strings.Index(section[1:], "\n## "); end >= 0 {
		section = section[:end+1]
	}
	documented := map[string]bool{}
	for _, name := range metricName.FindAllString(section, -1) {
		documented[name] = true
	}
	code := codeMetrics(t, filepath.Join(repoRoot, "internal"))
	if len(code) < 10 {
		t.Fatalf("found only %d metric names in the code; the search is broken", len(code))
	}
	for _, name := range slices.Sorted(maps.Keys(code)) {
		if !documented[name] {
			t.Errorf("%s: the metric %s is not described under ## GET /metrics in docs/monitoring.md.", code[name], name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(documented)) {
		if _, ok := code[name]; !ok {
			t.Errorf("docs/monitoring.md describes the metric %s, which the code does not write.", name)
		}
	}
}
