// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// userDocs returns README.md and every page under docs/, by path.
func userDocs(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(repoRoot, "docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	paths = append(paths, filepath.Join(repoRoot, "README.md"))
	docs := make(map[string]string, len(paths))
	for _, p := range paths {
		b, err := os.ReadFile(p) //nolint:gosec // A path in the repository, from a glob.
		if err != nil {
			t.Fatal(err)
		}
		name, err := filepath.Rel(repoRoot, p)
		if err != nil {
			t.Fatal(err)
		}
		docs[filepath.ToSlash(name)] = string(b)
	}
	return docs
}

// codeBlocks returns the contents of every fenced code block in a
// Markdown document.
func codeBlocks(markdown string) []string {
	var blocks []string
	var b strings.Builder
	in := false
	for _, line := range strings.Split(markdown, "\n") {
		fence := strings.HasPrefix(strings.TrimSpace(line), "```")
		switch {
		case fence && !in:
			in = true
			b.Reset()
		case fence:
			in = false
			blocks = append(blocks, b.String())
		case in:
			b.WriteString(line)
			b.WriteString("\n")
		}
	}
	return blocks
}

// flagLine matches a flag in the output of flag.PrintDefaults.
var flagLine = regexp.MustCompile(`(?m)^  -([a-z][a-z-]*)`)

// subcommandFlags returns the flags the usage text of subcommand name
// lists.
func subcommandFlags(t *testing.T, name string) []string {
	t.Helper()
	var usage bytes.Buffer
	if status := run([]string{name, "-h"}, io.Discard, &usage); status != exitOK {
		t.Fatalf("skywave %s -h returned %d", name, status)
	}
	var flags []string
	for _, m := range flagLine.FindAllStringSubmatch(usage.String(), -1) {
		flags = append(flags, m[1])
	}
	return flags
}

// TestCommandsDocumented checks every subcommand and flag of skywave, and
// every command of skywave ctl, against the documentation: each must be
// documented, and the documentation must name no subcommand that does
// not exist.
func TestCommandsDocumented(t *testing.T) {
	docs := userDocs(t)
	for _, c := range commands() {
		var pages []string
		for path, text := range docs {
			if strings.Contains(text, "skywave "+c.name) {
				pages = append(pages, path)
			}
		}
		if len(pages) == 0 {
			t.Errorf("no page of README.md or docs/ mentions skywave %s", c.name)
			continue
		}
		for _, f := range subcommandFlags(t, c.name) {
			mention := regexp.MustCompile(`(^|[\s(\[])-` + regexp.QuoteMeta(f) + `\b`)
			if !slices.ContainsFunc(pages, func(p string) bool { return mention.MatchString(docs[p]) }) {
				t.Errorf("the flag -%s of skywave %s is not documented on any page that mentions skywave %s (%s)", f, c.name, c.name, strings.Join(pages, ", "))
			}
		}
	}

	ctl := docs["docs/ctl.md"]
	for _, c := range ctlCommands() {
		if !strings.Contains(ctl, "\n### skywave ctl "+c.name+"\n") {
			t.Errorf("docs/ctl.md has no section headed skywave ctl %s", c.name)
		}
	}
	known := map[string]bool{"help": true}
	for _, c := range commands() {
		known[c.name] = true
	}
	ctlKnown := map[string]bool{}
	for _, c := range ctlCommands() {
		ctlKnown[c.name] = true
	}
	// Prose says "skywave" in other senses, so only commands in code
	// blocks are checked in this direction.
	named := regexp.MustCompile(`(?m)(?:^|[\s/=])skywave ([a-z][a-z-]*)(?: (?:-\S+ \S+ )*([a-z][a-z-]*))?`)
	for path, text := range docs {
		for _, m := range named.FindAllStringSubmatch(strings.Join(codeBlocks(text), "\n"), -1) {
			if !known[m[1]] {
				t.Errorf("%s names skywave %s, which is not a subcommand", path, m[1])
			}
			if m[1] == "ctl" && m[2] != "" && !ctlKnown[m[2]] {
				t.Errorf("%s names skywave ctl %s, which is not a ctl command", path, m[2])
			}
		}
	}
}
