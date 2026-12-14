// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	// sentenceEnd matches the end of a sentence and the space after it.
	sentenceEnd = regexp.MustCompile(`[.!?]["')]* \S`)
	// keyWord matches a configuration key, such as server.max_mounts, or
	// a name in snake case, such as fallback_started, which may start a
	// sentence in lower case.
	keyWord = regexp.MustCompile(`^[a-z][a-z0-9_]*(?:[._][a-z0-9_]+)+[,:]?$`)
	// numberedItem matches the marker of a numbered list item.
	numberedItem = regexp.MustCompile(`^\d+\. `)
)

// lowerStarts are the lower-case beginnings of sentences in the docs:
// paths of pages and mounts, commands, and the number 0.
var lowerStarts = []string{"docs/", "/", "skywave", "ffmpeg", "systemd", "systemctl", "dejitter", "0 "}

// startsSentence reports whether rest, the text after a sentence end and
// its space, begins a sentence. Text that goes on in lower case, such as
// the rest of a sentence after a quoted log message, does not.
func startsSentence(rest string) bool {
	if rest == "" {
		return false
	}
	if c := rest[0]; c >= 'A' && c <= 'Z' || c == '`' || c == '(' || c == '[' {
		return true
	}
	for _, s := range lowerStarts {
		if strings.HasPrefix(rest, s) {
			return true
		}
	}
	word, _, _ := strings.Cut(rest, " ")
	return keyWord.MatchString(word)
}

// proseProblems returns the numbers of the lines of a Markdown document
// that hold more than one sentence. Headings, fenced code blocks and HTML
// comments are not prose and are skipped.
func proseProblems(markdown string) []int {
	var bad []int
	code, comment := false, false
	for i, line := range strings.Split(markdown, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "```"):
			code = !code
			continue
		case code:
			continue
		case comment || strings.HasPrefix(trimmed, "<!--"):
			comment = !strings.Contains(trimmed, "-->")
			continue
		case strings.HasPrefix(trimmed, "#"):
			continue
		}
		// A list marker such as "1. " is not a sentence end.
		body := strings.TrimLeft(trimmed, "-*+ ")
		if m := numberedItem.FindString(body); m != "" {
			body = body[len(m):]
		}
		for _, loc := range sentenceEnd.FindAllStringIndex(body, -1) {
			if startsSentence(body[loc[1]-1:]) {
				bad = append(bad, i+1)
				break
			}
		}
	}
	return bad
}

func TestProseProblems(t *testing.T) {
	md := "<!--\nSPDX. Comment.\n-->\n# A. Heading\n\nOne sentence.\nTwo. Sentences.\n" +
		"Skywave logs \"Reloaded.\" with the mounts.\n- An item. Two.\n1. A step.\n```\ncode. Code.\n```\n" +
		"It ends. server.max_mounts is next.\nIt ends. /live is next.\nIt ends. [A link](a.md) is next.\n"
	got := proseProblems(md)
	want := []int{7, 9, 14, 15, 16}
	if len(got) != len(want) {
		t.Fatalf("proseProblems = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("proseProblems = %v, want %v", got, want)
		}
	}
}

// TestDocsOneSentencePerLine checks that every line of prose in README.md,
// CHANGELOG.md and docs/ holds one sentence, so that the pages can be
// read and changed sentence by sentence.
func TestDocsOneSentencePerLine(t *testing.T) {
	pages := []string{filepath.Join(repoRoot, "README.md"), filepath.Join(repoRoot, "CHANGELOG.md")}
	err := filepath.WalkDir(filepath.Join(repoRoot, "docs"), func(path string, d fs.DirEntry, err error) error {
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
	for _, page := range pages {
		data, err := os.ReadFile(page) //nolint:gosec // Paths come from walking the repository's own docs.
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range proseProblems(string(data)) {
			t.Errorf("Line %d of %s holds more than one sentence; put each sentence on its own line.", line, page)
		}
	}
}
