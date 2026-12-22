// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	// inlineCode matches a code span.
	inlineCode = regexp.MustCompile("`[^`]*`")
	// bareTag matches what Markdown takes for an HTML tag.
	bareTag = regexp.MustCompile(`</?[A-Za-z][A-Za-z0-9-]*(?:\s[^<>]*)?/?>`)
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
// that hold more than one sentence, and of those that name an HTML or XML
// tag outside code, which a rendered page leaves out. Headings, fenced
// code blocks and HTML comments are not prose and are skipped.
func proseProblems(markdown string) (bad, tags []int) {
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
		if bareTag.MatchString(inlineCode.ReplaceAllString(trimmed, "")) {
			tags = append(tags, i+1)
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
	return bad, tags
}

func TestProseProblems(t *testing.T) {
	md := "<!--\nSPDX. Comment.\n-->\n# A. Heading\n\nOne sentence.\nTwo. Sentences.\n" +
		"Skywave logs \"Reloaded.\" with the mounts.\n- An item. Two.\n1. A step.\n```\ncode. Code.\n```\n" +
		"It ends. server.max_mounts is next.\nIt ends. /live is next.\nIt ends. [A link](a.md) is next.\n" +
		"The <hidden> tag.\nThe `<hidden>` tag, <https://example.com/> and 1 < 2 > 0.\nA <mount type=\"default\"> block.\n"
	got, tags := proseProblems(md)
	if !slices.Equal(tags, []int{17, 19}) {
		t.Errorf("proseProblems found tags on lines %v, want 17 and 19", tags)
	}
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
// read and changed sentence by sentence, and no tag outside code.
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
		sentences, tags := proseProblems(string(data))
		for _, line := range tags {
			t.Errorf("Line %d of %s names a tag outside code, which the rendered page leaves out; put it between backquotes.", line, page)
		}
		for _, line := range sentences {
			t.Errorf("Line %d of %s holds more than one sentence; put each sentence on its own line.", line, page)
		}
	}
}
