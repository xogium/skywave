// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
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

// observePath is the import path of the package that defines observe.ID.
const observePath = "github.com/xogium/skywave/internal/observe"

// idPattern is the form of a message ID.
var idPattern = regexp.MustCompile(`^SW-[A-Z0-9]+(-[A-Z0-9]+)*$`)

// idUse is one call to observe.ID.
type idUse struct {
	id  string
	pos token.Position
}

// messageIDs returns every message ID that file passes to observe.ID or
// observe.NewMessageID, and a problem for each call whose argument is
// not a string literal, which the drift check could not read.
func messageIDs(fset *token.FileSet, file *ast.File) (uses []idUse, problems []string) {
	// Inside package observe, ID and NewMessageID are called
	// unqualified; elsewhere through the name observe is imported as.
	qualifier := ""
	if file.Name.Name != "observe" {
		qualifier = "-"
		for _, imp := range file.Imports {
			if p, err := strconv.Unquote(imp.Path.Value); err != nil || p != observePath {
				continue
			}
			qualifier = "observe"
			if imp.Name != nil {
				qualifier = imp.Name.Name
			}
		}
		if qualifier == "-" {
			return nil, nil
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || !isIDFunc(call.Fun, qualifier) {
			return true
		}
		pos := fset.Position(call.Pos())
		if len(call.Args) != 1 {
			problems = append(problems, fmt.Sprintf("%s: observe.ID is called with %d arguments.", pos, len(call.Args)))
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			problems = append(problems, fmt.Sprintf("%s: observe.ID and observe.NewMessageID must be called with a string literal, so that the message ID can be checked against docs/troubleshooting.md.", pos))
			return true
		}
		id, err := strconv.Unquote(lit.Value)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: the message ID %s could not be read: %v.", pos, lit.Value, err))
			return true
		}
		uses = append(uses, idUse{id: id, pos: pos})
		return true
	})
	return uses, problems
}

// idFuncs are the functions in package observe that take a message ID.
var idFuncs = map[string]bool{"ID": true, "NewMessageID": true}

// isIDFunc reports whether fun names observe.ID or
// observe.NewMessageID: the bare name when qualifier is empty,
// qualifier.Name otherwise.
func isIDFunc(fun ast.Expr, qualifier string) bool {
	if qualifier == "" {
		id, ok := fun.(*ast.Ident)
		return ok && idFuncs[id.Name]
	}
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok || !idFuncs[sel.Sel.Name] {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == qualifier
}

// documentedIDs returns the message ID of every "## SW-..." heading in a
// Markdown page, with the line it is on.
func documentedIDs(markdown string) map[string][]int {
	ids := make(map[string][]int)
	for i, line := range strings.Split(markdown, "\n") {
		if id, ok := strings.CutPrefix(strings.TrimRight(line, " \t\r"), "## "); ok && strings.HasPrefix(id, "SW-") {
			ids[id] = append(ids[id], i+1)
		}
	}
	return ids
}

// sourceFiles returns every non-test Go file under the repository's cmd
// and internal directories, outside testdata.
func sourceFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return filepath.SkipDir
			}
			if !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return files
}

// TestLogIDsDocumented checks that every message ID used in the code has
// an entry in docs/troubleshooting.md, and that every entry there is for
// an ID the code uses.
func TestLogIDsDocumented(t *testing.T) {
	fset := token.NewFileSet()
	used := make(map[string][]token.Position)
	for _, path := range sourceFiles(t) {
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("could not parse %s: %v", path, err)
		}
		uses, problems := messageIDs(fset, file)
		for _, p := range problems {
			t.Error(p)
		}
		for _, u := range uses {
			used[u.id] = append(used[u.id], u.pos)
		}
	}
	if len(used) == 0 {
		t.Fatal("no calls to observe.ID were found; the log message check would check nothing.")
	}

	page := filepath.Join(repoRoot, "docs", "troubleshooting.md")
	data, err := os.ReadFile(page) //nolint:gosec // A fixed path in the repository.
	if err != nil {
		t.Fatal(err)
	}
	documented := documentedIDs(string(data))

	for _, id := range slices.Sorted(maps.Keys(used)) {
		pos := used[id][0]
		if !idPattern.MatchString(id) {
			t.Errorf("%s: the message ID %q is not of the form SW-WORD-WORD, in capital letters and digits.", pos, id)
		}
		if _, ok := documented[id]; !ok {
			t.Errorf("%s: the message ID %s has no entry in docs/troubleshooting.md; add a \"## %s\" section saying what it means and what to do.", pos, id, id)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(documented)) {
		lines := documented[id]
		if _, ok := used[id]; !ok {
			t.Errorf("docs/troubleshooting.md:%d documents %s, which the code never logs; remove the section or correct its ID.", lines[0], id)
		}
		if len(lines) > 1 {
			t.Errorf("docs/troubleshooting.md documents %s more than once, on lines %v.", id, lines)
		}
	}
}

func TestMessageIDs(t *testing.T) {
	src := `package x

import (
	"log/slog"

	obs "github.com/xogium/skywave/internal/observe"
)

// observe.ID("SW-IN-A-COMMENT") is not a call.
func f(log *slog.Logger, id string) {
	log.Warn("a", obs.ID("SW-ONE"))
	log.Error("b", obs.ID(` + "`SW-TWO`" + `))
	log.Warn("c", obs.ID(id))
	log.Warn("d", other.ID("SW-NOT-OURS"))
	_ = obs.NewMessageID("SW-THREE")
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "x.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	uses, problems := messageIDs(fset, file)
	var ids []string
	for _, u := range uses {
		ids = append(ids, u.id)
	}
	if !slices.Equal(ids, []string{"SW-ONE", "SW-TWO", "SW-THREE"}) {
		t.Errorf("messageIDs found %q, want SW-ONE, SW-TWO and SW-THREE", ids)
	}
	if len(problems) != 1 || !strings.HasPrefix(problems[0], "x.go:13:") {
		t.Errorf("problems = %q, want one for the call on line 13 with a variable", problems)
	}

	inObserve := "package observe\n\nfunc g() { _ = ID(\"SW-INSIDE\") }\n"
	file, err = parser.ParseFile(fset, "observe.go", inObserve, 0)
	if err != nil {
		t.Fatal(err)
	}
	if uses, _ := messageIDs(fset, file); len(uses) != 1 || uses[0].id != "SW-INSIDE" {
		t.Errorf("messageIDs inside package observe = %+v, want SW-INSIDE", uses)
	}

	noImport := "package y\n\nfunc h() { _ = observe.ID(\"SW-UNRELATED\") }\n"
	file, err = parser.ParseFile(fset, "y.go", noImport, 0)
	if err != nil {
		t.Fatal(err)
	}
	if uses, _ := messageIDs(fset, file); len(uses) != 0 {
		t.Errorf("messageIDs in a file that does not import observe = %+v, want none", uses)
	}
}

func TestDocumentedIDs(t *testing.T) {
	md := "# Troubleshooting\n\n## SW-ONE\n\ntext\n\n## Not an ID\n\n## SW-TWO  \n\n### SW-DEEPER\n\n## SW-ONE\n"
	got := documentedIDs(md)
	if len(got) != 2 || !slices.Equal(got["SW-ONE"], []int{3, 13}) || !slices.Equal(got["SW-TWO"], []int{9}) {
		t.Errorf("documentedIDs = %v, want SW-ONE on lines 3 and 13 and SW-TWO on line 9", got)
	}
}
