// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"bufio"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// referencePath is docs/configuration.md relative to this package.
const referencePath = "../../docs/configuration.md"

// requiredMarker stands for a documented required key in the map
// documentedDefaults returns.
const requiredMarker = "(required)"

var (
	// keyHeading matches a level-three heading naming a dotted key.
	keyHeading = regexp.MustCompile(`^### ([a-z0-9_]+(?:\.[a-z0-9_]+)+)$`)
	// defaultLine matches the Default line under a key heading.
	defaultLine = regexp.MustCompile("^Default: `(.*)`$")
	// requiredLine marks a key that has no default.
	requiredLine = "Default: none; this key is required."
)

// documentedDefaults reads a configuration reference and returns each
// documented key with its documented default, or an empty string where
// the key has no Default line.
func documentedDefaults(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := os.Open(path) //nolint:gosec // The path is a fixed repository file or a test temporary file.
	if err != nil {
		t.Fatalf("could not open the configuration reference: %v", err)
	}
	defer f.Close() //nolint:errcheck // Read-only file.
	docs := make(map[string]string)
	current := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if m := keyHeading.FindStringSubmatch(line); m != nil {
			current = m[1]
			if _, dup := docs[current]; dup {
				t.Errorf("%s documents %s more than once.", path, current)
			}
			docs[current] = ""
			continue
		}
		if strings.HasPrefix(line, "#") {
			current = ""
			continue
		}
		if m := defaultLine.FindStringSubmatch(line); m != nil && current != "" {
			docs[current] = m[1]
		}
		if line == requiredLine && current != "" {
			docs[current] = requiredMarker
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("could not read the configuration reference: %v", err)
	}
	return docs
}

// TestConfigReferenceMatchesSchema fails when docs/configuration.md misses
// a key, documents a key that does not exist, or gives a wrong default.
func TestConfigReferenceMatchesSchema(t *testing.T) {
	docs := documentedDefaults(t, referencePath)
	inSchema := make(map[string]bool)
	for _, k := range Keys() {
		if k.Inherits != "" {
			// [[mount]] tables take every key of [mount_defaults], which
			// is documented once, under its own name.
			if _, ok := docs[k.Path]; ok {
				t.Errorf("docs/configuration.md documents %s on its own; it is the same setting as %s, so document it only there.", k.Path, k.Inherits)
			}
			continue
		}
		inSchema[k.Path] = true
		got, ok := docs[k.Path]
		want := k.Default
		if k.Required {
			want = requiredMarker
		}
		switch {
		case !ok:
			t.Errorf("docs/configuration.md does not document the key %s; add a \"### %s\" section with its type, default and effect.", k.Path, k.Path)
		case k.Required && got != requiredMarker:
			t.Errorf("docs/configuration.md must mark %s with the line %q, because it is required.", k.Path, requiredLine)
		case got != want:
			t.Errorf("docs/configuration.md gives the default of %s as `%s`, but the code's default is `%s`.", k.Path, got, want)
		}
	}
	var extra []string
	inherited := make(map[string]bool)
	for _, k := range Keys() {
		if k.Inherits != "" {
			inherited[k.Path] = true
		}
	}
	for key := range docs {
		if !inSchema[key] && !inherited[key] {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	for _, key := range extra {
		t.Errorf("docs/configuration.md documents the key %s, which does not exist in the configuration schema.", key)
	}
}

func TestDocumentedDefaultsParser(t *testing.T) {
	path := t.TempDir() + "/ref.md"
	content := "# Title\n\n## Table\n\n### a.b\n\nType: x.\n\nDefault: `\"1s\"`\n\n### a.c\n\nNo default line.\n\n## Not a key\n\nDefault: `ignored`\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got := documentedDefaults(t, path)
	if len(got) != 2 || got["a.b"] != `"1s"` || got["a.c"] != "" {
		t.Errorf("documentedDefaults = %q, want a.b with \"1s\" and a.c with no default", got)
	}
}

// TestReservedNamesDocumented checks that the mount.path section of the
// configuration reference names every path segment mount paths may not
// use.
func TestReservedNamesDocumented(t *testing.T) {
	data, err := os.ReadFile(referencePath)
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(data), "\n### mount.path\n")
	if !ok {
		t.Fatalf("%s has no mount.path section.", referencePath)
	}
	section, _, _ = strings.Cut(section, "\n#")
	words := strings.FieldsFunc(section, func(r rune) bool { return r == ' ' || r == ',' || r == '\n' || r == '`' })
	for _, name := range ReservedFirstSegments() {
		if !slices.Contains(words, name) && !slices.Contains(words, name+".") {
			t.Errorf("the mount.path section of %s does not name %s, which mount paths may not start with.", referencePath, name)
		}
	}
	for _, name := range ReservedSubresources() {
		if !slices.Contains(words, name) && !slices.Contains(words, name+".") {
			t.Errorf("the mount.path section of %s does not name %s, which mount paths may not contain.", referencePath, name)
		}
	}
}
