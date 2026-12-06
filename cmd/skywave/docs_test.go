// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repoRoot is the repository root relative to this package.
const repoRoot = "../.."

// tomlBlocks returns the contents of every fenced code block tagged toml
// in a Markdown document, with the line each block starts on.
func tomlBlocks(markdown string) (blocks []string, lines []int) {
	var b strings.Builder
	in := false
	start := 0
	for i, line := range strings.Split(markdown, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case !in && trimmed == "```toml":
			in, start = true, i+2
			b.Reset()
		case in && trimmed == "```":
			in = false
			blocks = append(blocks, b.String())
			lines = append(lines, start)
		case in:
			b.WriteString(line)
			b.WriteString("\n")
		}
	}
	return blocks, lines
}

// checkFile runs "skywave check" on path and fails the test with its
// output if the file is not a valid configuration.
func checkFile(t *testing.T, path, describe string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if status := run([]string{"check", "-config", path}, &stdout, &stderr); status != exitOK {
		t.Errorf("%s fails skywave check with status %d:\n%s", describe, status, stderr.String())
	}
}

// TestExampleConfigsPass runs every file in docs/examples and every TOML
// block in README.md and docs/ through skywave check.
func TestExampleConfigsPass(t *testing.T) {
	examples, err := filepath.Glob(filepath.Join(repoRoot, "docs", "examples", "*.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(examples) == 0 {
		t.Fatal("docs/examples contains no .toml files; the example check would check nothing.")
	}
	for _, path := range examples {
		checkFile(t, path, path)
	}

	pages := []string{filepath.Join(repoRoot, "README.md")}
	err = filepath.WalkDir(filepath.Join(repoRoot, "docs"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".md") {
			pages = append(pages, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, page := range pages {
		data, err := os.ReadFile(page) //nolint:gosec // Paths come from walking the repository's own docs.
		if err != nil {
			t.Fatal(err)
		}
		blocks, lines := tomlBlocks(string(data))
		for i, block := range blocks {
			tmp := filepath.Join(dir, "block.toml")
			if err := os.WriteFile(tmp, []byte(block), 0o600); err != nil {
				t.Fatal(err)
			}
			checkFile(t, tmp, fmt.Sprintf("The TOML block starting on line %d of %s", lines[i], page))
		}
	}
}

func TestTOMLBlocks(t *testing.T) {
	md := "text\n```toml\na = 1\n```\n```sh\nls\n```\n  ```toml\nb = 2\nc = 3\n  ```\n"
	blocks, lines := tomlBlocks(md)
	want := []string{"a = 1\n", "b = 2\nc = 3\n"}
	if len(blocks) != 2 || blocks[0] != want[0] || blocks[1] != want[1] {
		t.Errorf("tomlBlocks = %q, want %q", blocks, want)
	}
	if len(lines) != 2 || lines[0] != 3 || lines[1] != 9 {
		t.Errorf("block start lines = %v, want [3 9]", lines)
	}
}
