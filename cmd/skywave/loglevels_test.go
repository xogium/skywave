// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// modulePath is the import path prefix of Skywave's own packages.
const modulePath = "github.com/xogium/skywave"

// listedPackage is the part of go list's JSON output the check uses.
type listedPackage struct {
	ImportPath string
	Dir        string
	GoFiles    []string
	Export     string
	Standard   bool
}

// listPackages runs go list in the repository on every package and its
// dependencies, with export data built, and returns them.
func listPackages(t *testing.T) []listedPackage {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "go", "list", "-export", "-deps",
		"-json=ImportPath,Dir,GoFiles,Export,Standard", "./...")
	cmd.Dir = repoRoot
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list failed: %v\n%s", err, stderr.String())
	}
	var pkgs []listedPackage
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listedPackage
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("could not read the output of go list: %v", err)
		}
		pkgs = append(pkgs, p)
	}
	return pkgs
}

// exportImporter returns an importer that reads the export data go list
// reported for each package.
func exportImporter(fset *token.FileSet, pkgs []listedPackage) types.Importer {
	exports := make(map[string]string, len(pkgs))
	for _, p := range pkgs {
		exports[p.ImportPath] = p.Export
	}
	return importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		file := exports[path]
		if file == "" {
			return nil, fmt.Errorf("go list reported no export data for %s", path)
		}
		return os.Open(file) //nolint:gosec // A file in the build cache named by go list.
	})
}

// unidentifiedWarnings returns a problem for every call in files that
// logs at warning level or above through log/slog without passing a
// message ID among its arguments: a call to observe.ID, or to the Attr
// method of an observe.MessageID, which only observe.NewMessageID makes
// from a literal. A call whose level is not a constant counts as a
// warning, since it may be one. It also returns a problem for every
// observe.MessageID written as a composite literal, which would carry
// no ID.
func unidentifiedWarnings(fset *token.FileSet, files []*ast.File, info *types.Info) []string {
	var problems []string
	for _, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			fn := callee(call, info)
			if fn == nil {
				return true
			}
			level, ok := slogLevel(fn.FullName())
			if !ok {
				return true
			}
			if level == levelFromArgument {
				if len(call.Args) < 2 {
					return true
				}
				level = slog.LevelWarn // Unless the level is a known constant, it may be a warning.
				if v := info.Types[call.Args[1]].Value; v != nil {
					if lv, exact := constant.Int64Val(constant.ToInt(v)); exact {
						level = slog.Level(lv)
					}
				}
			}
			if level < slog.LevelWarn || carriesID(call.Args, info) {
				return true
			}
			problems = append(problems, fmt.Sprintf("%s: this %s is logged without a message ID; pass observe.ID(\"SW-...\") among its arguments and document the ID in docs/troubleshooting.md.",
				fset.Position(call.Pos()), levelName(level)))
			return true
		})
		if file.Name.Name == "observe" {
			continue // NewMessageID itself builds the one valid literal.
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if named, ok := info.Types[lit].Type.(*types.Named); ok && named.Obj().Pkg() != nil &&
				named.Obj().Pkg().Path() == observePath && named.Obj().Name() == "MessageID" {
				problems = append(problems, fmt.Sprintf("%s: an observe.MessageID is written as a literal, so it carries no ID; make it with observe.NewMessageID(\"SW-...\").",
					fset.Position(lit.Pos())))
			}
			return true
		})
	}
	return problems
}

// levelFromArgument marks the slog functions whose level is their
// second argument.
const levelFromArgument slog.Level = -1 << 10

// slogLevel returns the level a log/slog function or method logs at,
// given its full name, and whether it is a logging call at all.
func slogLevel(fullName string) (slog.Level, bool) {
	name, ok := strings.CutPrefix(fullName, "(*log/slog.Logger).")
	if !ok {
		name, ok = strings.CutPrefix(fullName, "log/slog.")
	}
	if !ok {
		return 0, false
	}
	switch name {
	case "Debug", "DebugContext":
		return slog.LevelDebug, true
	case "Info", "InfoContext":
		return slog.LevelInfo, true
	case "Warn", "WarnContext":
		return slog.LevelWarn, true
	case "Error", "ErrorContext":
		return slog.LevelError, true
	case "Log", "LogAttrs":
		return levelFromArgument, true
	}
	return 0, false
}

// levelName names level for a problem message.
func levelName(level slog.Level) string {
	if level >= slog.LevelError {
		return "error"
	}
	return "warning"
}

// callee returns the function or method call calls, or nil if it calls
// something else, such as a function value or a conversion.
func callee(call *ast.CallExpr, info *types.Info) *types.Func {
	var id *ast.Ident
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		id = fun
	case *ast.SelectorExpr:
		id = fun.Sel
	default:
		return nil
	}
	fn, _ := info.Uses[id].(*types.Func)
	return fn
}

// carriesID reports whether a call to observe.ID or to
// observe.MessageID's Attr method appears anywhere in args, including
// inside an append whose result is spread.
func carriesID(args []ast.Expr, info *types.Info) bool {
	found := false
	for _, arg := range args {
		ast.Inspect(arg, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if fn := callee(call, info); fn != nil &&
					(fn.FullName() == observePath+".ID" || fn.FullName() == "("+observePath+".MessageID).Attr") {
					found = true
				}
			}
			return !found
		})
	}
	return found
}

// TestWarningsCarryIDs type-checks every Skywave package and checks that
// each warning and error it logs carries a message ID, so that it can be
// looked up in docs/troubleshooting.md.
func TestWarningsCarryIDs(t *testing.T) {
	pkgs := listPackages(t)
	fset := token.NewFileSet()
	imp := exportImporter(fset, pkgs)
	checked := 0
	for _, p := range pkgs {
		if p.Standard || !strings.HasPrefix(p.ImportPath, modulePath+"/") || len(p.GoFiles) == 0 {
			continue
		}
		var files []*ast.File
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("could not parse %s: %v", name, err)
			}
			files = append(files, f)
		}
		info := &types.Info{Types: make(map[ast.Expr]types.TypeAndValue), Uses: make(map[*ast.Ident]types.Object)}
		if _, err := (&types.Config{Importer: imp}).Check(p.ImportPath, fset, files, info); err != nil {
			t.Fatalf("could not type-check %s: %v", p.ImportPath, err)
		}
		for _, problem := range unidentifiedWarnings(fset, files, info) {
			t.Error(problem)
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no Skywave packages were type-checked; the check would check nothing.")
	}
}

func TestUnidentifiedWarnings(t *testing.T) {
	src := `package x

import (
	"context"
	"log/slog"

	obs "github.com/xogium/skywave/internal/observe"
)

type other struct{}

func (other) Warn(string) {}

func f(log *slog.Logger, level slog.Level, attrs []any, held obs.MessageID) {
	log.Info("fine")
	log.Warn("fine", obs.ID("SW-A"))
	log.Error("fine", append([]any{obs.ID("SW-B")}, attrs...)...)
	log.Log(context.Background(), slog.LevelDebug, "fine")
	other{}.Warn("fine")
	log.Warn("fine", held.Attr())
	log.Warn("no id")
	log.ErrorContext(context.Background(), "no id", "id", "SW-C")
	log.Log(context.Background(), slog.LevelError+1, "no id")
	log.Log(context.Background(), level, "no id")
	slog.Warn("no id")
	log.With(obs.ID("SW-D")).Warn("no id at the call")
	log.Warn("no id", obs.MessageID{}.Attr())
}
`
	pkgs := listPackages(t)
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: make(map[ast.Expr]types.TypeAndValue), Uses: make(map[*ast.Ident]types.Object)}
	if _, err := (&types.Config{Importer: exportImporter(fset, pkgs)}).Check("x", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	problems := unidentifiedWarnings(fset, []*ast.File{file}, info)
	var lines []string
	for _, p := range problems {
		lines = append(lines, p[:strings.Index(p, ": ")])
	}
	want := []string{"x.go:21:2", "x.go:22:2", "x.go:23:2", "x.go:24:2", "x.go:25:2", "x.go:26:2", "x.go:27:20"}
	if strings.Join(lines, " ") != strings.Join(want, " ") {
		t.Errorf("problems at %v, want %v:\n%s", lines, want, strings.Join(problems, "\n"))
	}
	if len(problems) > 0 && !strings.Contains(problems[1], "this error is logged") {
		t.Errorf("an error is described as %q", problems[1])
	}
}
