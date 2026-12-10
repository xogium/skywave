// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package server

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/observe"
	"github.com/xogium/skywave/internal/observe/observetest"
)

// endpointHeading matches a documentation heading that names an
// endpoint, such as "## GET /admin/metadata".
var endpointHeading = regexp.MustCompile(`^## ([A-Z]+) (/\S*)$`)

// documentedEndpoints returns every "METHOD /path" heading in markdown,
// with the line it is on.
func documentedEndpoints(markdown string) map[string][]int {
	found := make(map[string][]int)
	for i, line := range strings.Split(markdown, "\n") {
		if m := endpointHeading.FindStringSubmatch(strings.TrimRight(line, " \t\r")); m != nil {
			key := m[1] + " " + m[2]
			found[key] = append(found[key], i+1)
		}
	}
	return found
}

// TestEndpointsDocumented checks that every endpoint the server routes
// has a "## METHOD /path" section in the documentation, and that every
// such section names an endpoint the server routes.
func TestEndpointsDocumented(t *testing.T) {
	s := mustNew(t, testConfig(1), observe.NewLogger(&observetest.Logs{}, observe.Options{}))
	routed := make(map[string]bool)
	for _, p := range s.routes.patterns() {
		routed[p] = true
	}
	if len(routed) == 0 {
		t.Fatal("the server routes no endpoints; the documentation check would check nothing.")
	}

	pages, err := filepath.Glob(filepath.Join("..", "..", "docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	documented := make(map[string][]string)
	for _, page := range pages {
		data, err := os.ReadFile(page) //nolint:gosec // A page in the repository's docs directory.
		if err != nil {
			t.Fatal(err)
		}
		name := "docs/" + filepath.Base(page)
		for key, lines := range documentedEndpoints(string(data)) {
			for _, line := range lines {
				documented[key] = append(documented[key], name+":"+strconv.Itoa(line))
			}
		}
	}

	for _, key := range slices.Sorted(maps.Keys(routed)) {
		if _, ok := documented[key]; !ok {
			t.Errorf("the server routes %s, but no page under docs/ has a \"## %s\" section; add one to docs/admin.md describing it.", key, key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(documented)) {
		where := documented[key]
		if !routed[key] {
			t.Errorf("%s documents %s, which the server does not route; remove the section or correct its method or path.", where[0], key)
		}
		if len(where) > 1 {
			t.Errorf("%s is documented more than once, at %s.", key, strings.Join(where, ", "))
		}
	}
}

func TestDocumentedEndpoints(t *testing.T) {
	md := "# Admin\n\n## GET /admin/metadata\n\n## Not an endpoint\n\n## PUT /x  \n\n### GET /deeper\n\n## get /lower\n"
	got := documentedEndpoints(md)
	if len(got) != 2 || !slices.Equal(got["GET /admin/metadata"], []int{3}) || !slices.Equal(got["PUT /x"], []int{7}) {
		t.Errorf("documentedEndpoints = %v, want GET /admin/metadata on line 3 and PUT /x on line 7", got)
	}
}
