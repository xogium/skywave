// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
)

var (
	// mdLink matches a Markdown link and captures its target.
	mdLink = regexp.MustCompile(`\]\(([^()\s]+)\)`)
	// mdHeading matches a Markdown heading and captures its text.
	mdHeading = regexp.MustCompile(`^#{1,6} (.+)$`)
	// bareDocPage matches the path of a documentation page.
	bareDocPage = regexp.MustCompile(`\bdocs/[a-z-]+\.md\b`)
	// blobURL is the address of a file of the repository on GitHub, for
	// links out of docs/, which the packages and the site do not carry.
	blobURL = "https://github.com/xogium/skywave/blob/main/"
)

// headingSlug returns the anchor GitHub gives a heading: its text in
// lower case, with everything left out but letters, digits, hyphens,
// underscores and spaces, and the spaces turned into hyphens.
func headingSlug(heading string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == ' ':
			return '-'
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
			return unicode.ToLower(r)
		}
		return -1
	}, strings.TrimSpace(heading))
}

// prose calls f with each line of a Markdown document outside fenced code
// blocks and HTML comments, and the line's number.
func prose(markdown string, f func(n int, line string)) {
	code, comment := false, false
	for i, line := range strings.Split(markdown, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "```"):
			code = !code
		case code:
		case comment || strings.HasPrefix(trimmed, "<!--"):
			comment = !strings.Contains(trimmed, "-->")
		default:
			f(i+1, line)
		}
	}
}

// anchors returns the anchors of the headings of a Markdown document. A
// slug used more than once gets -1, -2 and so on from its second use.
func anchors(markdown string) map[string]bool {
	found := map[string]bool{}
	used := map[string]int{}
	prose(markdown, func(_ int, line string) {
		m := mdHeading.FindStringSubmatch(line)
		if m == nil {
			return
		}
		slug := headingSlug(m[1])
		n := used[slug]
		used[slug]++
		if n > 0 {
			slug = fmt.Sprintf("%s-%d", slug, n)
		}
		found[slug] = true
	})
	return found
}

// linkProblems returns what is wrong with the links of pages, which maps
// the path of each page from the repository root to its text. exists
// reports whether the repository has a file that is not one of the pages.
func linkProblems(pages map[string]string, exists func(string) bool) []string {
	var problems []string
	for _, page := range slices.Sorted(maps.Keys(pages)) {
		prose(pages[page], func(n int, line string) {
			for _, m := range mdLink.FindAllStringSubmatch(line, -1) {
				target, inRepo := strings.CutPrefix(m[1], blobURL)
				if !inRepo && strings.Contains(target, "://") {
					continue
				}
				file, anchor, hasAnchor := strings.Cut(target, "#")
				switch {
				case file == "":
					file = page
				case !inRepo:
					file = path.Join(path.Dir(page), file)
				}
				if !inRepo && strings.HasPrefix(page, "docs/") && !strings.HasPrefix(file, "docs/") {
					problems = append(problems, fmt.Sprintf("line %d of %s links to %s, outside docs/; link to it on GitHub instead", n, page, m[1]))
					continue
				}
				text, isPage := pages[file]
				if !isPage && !exists(file) {
					problems = append(problems, fmt.Sprintf("line %d of %s links to %s, which does not exist", n, page, m[1]))
					continue
				}
				if hasAnchor && !anchors(text)[anchor] {
					problems = append(problems, fmt.Sprintf("line %d of %s links to %s, but %s has no heading with that anchor", n, page, m[1], file))
				}
			}
			if bare := bareDocPage.FindString(mdLink.ReplaceAllString(line, "")); bare != "" {
				problems = append(problems, fmt.Sprintf("line %d of %s names %s without linking to it", n, page, bare))
			}
		})
	}
	return problems
}

func TestLinkProblems(t *testing.T) {
	pages := map[string]string{
		"README.md": "# R\n[ok](docs/a.md#a-title) [gone](docs/c.md) [web](https://example.com/x#y)\n```\n[code](nothing.md)\n```\n",
		"docs/a.md": "# A title\n## Again\n## Again\n## GET /{mount}/x.m3u8\n### server.max_mounts\n" +
			"[b](b.md#same) [2](#again-1) [g](#get-mountxm3u8) [k](#servermax_mounts)\n" +
			"[no](#again-2) [out](../README.md) [file](examples/x.toml)\nSee docs/b.md.\n" +
			"[log](" + blobURL + "CHANGELOG.md) [bad](" + blobURL + "NONE.md)\n",
		"docs/b.md": "# B\n## Same\n",
	}
	got := linkProblems(pages, func(p string) bool { return p == "CHANGELOG.md" || p == "docs/examples/x.toml" })
	want := []string{
		"line 2 of README.md links to docs/c.md, which does not exist",
		"line 7 of docs/a.md links to #again-2, but docs/a.md has no heading with that anchor",
		"line 7 of docs/a.md links to ../README.md, outside docs/; link to it on GitHub instead",
		"line 8 of docs/a.md names docs/b.md without linking to it",
		"line 9 of docs/a.md links to " + blobURL + "NONE.md, which does not exist",
	}
	if !slices.Equal(got, want) {
		t.Errorf("linkProblems returned:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestDocsLinks checks that every link of README.md and docs/ to a file of
// the repository, and to a heading in it, leads somewhere, that pages name
// each other with links, and that docs/README.md links to every page.
func TestDocsLinks(t *testing.T) {
	pages := userDocs(t)
	for _, p := range linkProblems(pages, func(p string) bool {
		_, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(p)))
		return err == nil
	}) {
		t.Error(p)
	}
	linked := map[string]bool{}
	for _, m := range mdLink.FindAllStringSubmatch(pages["docs/README.md"], -1) {
		linked["docs/"+m[1]] = true
	}
	for page := range pages {
		if strings.HasPrefix(page, "docs/") && page != "docs/README.md" && !linked[page] {
			t.Errorf("docs/README.md does not link to %s", page)
		}
	}
}
