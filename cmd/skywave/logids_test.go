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

	"github.com/xogium/skywave/internal/observe"
)

// observePath is the import path of the package that defines observe.ID.
const observePath = "github.com/xogium/skywave/internal/observe"

// idPattern is the form of a message ID.
var idPattern = regexp.MustCompile(`^SW-[A-Z0-9]+(-[A-Z0-9]+)*$`)

// idUse is one call to observe.ID.
type idUse struct {
	id  string
	pos token.Position
	// message is the log line the ID is logged with: the string
	// literal the call that takes observe.ID's result starts with, or
	// empty when there is none, as for observe.NewMessageID.
	message string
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
	// messages maps each observe.ID call to the message of the log
	// call that takes it as an argument.
	messages := make(map[*ast.CallExpr]string)
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		msg, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		for _, a := range call.Args[1:] {
			if c, ok := a.(*ast.CallExpr); ok && isIDFunc(c.Fun, qualifier) {
				messages[c] = msg
			}
		}
		return true
	})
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
		uses = append(uses, idUse{id: id, pos: pos, message: messages[call]})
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
// idFamilies are the message IDs logged with more than one log line,
// each for variants of one situation that its entry in
// docs/troubleshooting.md describes together. Add an ID here only with
// its entry describing every line it is logged with.
var idFamilies = map[string]string{
	"SW-CONFIG-INVALID":            "a problem in the file, or what the file describes could not be set up",
	"SW-METADATA-REFUSED":          "an Icecast or a Shoutcast metadata update",
	"SW-WEB-PAGE-FAILED":           "a page, or the QR code drawn on it",
	"SW-SHOUTCAST-LOGIN-INVALID":   "a Shoutcast or an Ultravox login",
	"SW-SHOUTCAST-HEADERS-INVALID": "Shoutcast header lines or Ultravox setup messages",
	"SW-FALLBACK-REFUSED":          "each reason a fallback stream is not played",
	"SW-EVENT-WEBHOOK-FAILED":      "an event that could not be encoded or sent",
	"SW-CONNECTION-LIMIT":          "the per-address limit or the open-file limit",
	"SW-HTTP-PANIC":                "a panic in each kind of connection",
	"SW-SHUTDOWN-TIMEOUT":          "connections closed or abandoned at shutdown",
	"SW-FILE-LIMIT-LOW":            "a low open-file limit, or one that could not be read",
}

// TestOneMessagePerID checks that every log line logged with a message
// ID is the same line wherever the ID is used, unless idFamilies lists
// it, so that an ID's entry in docs/troubleshooting.md describes every
// way it is logged.
func TestOneMessagePerID(t *testing.T) {
	fset := token.NewFileSet()
	first := make(map[string]idUse)
	checked := 0
	for _, path := range sourceFiles(t) {
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("could not parse %s: %v", path, err)
		}
		uses, _ := messageIDs(fset, file)
		for _, u := range uses {
			if u.message == "" {
				continue
			}
			checked++
			f, ok := first[u.id]
			if !ok {
				first[u.id] = u
				continue
			}
			if _, family := idFamilies[u.id]; !family && f.message != u.message {
				t.Errorf("%s: %s is logged as %q, but %s logs it as %q; give each message its own ID.", u.pos, u.id, u.message, f.pos, f.message)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no log line with a message ID was found; the check would check nothing.")
	}
	for _, id := range slices.Sorted(maps.Keys(idFamilies)) {
		if _, ok := first[id]; !ok {
			t.Errorf("idFamilies lists %s, which no log line uses; remove it.", id)
		}
	}
}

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

// boundedIDs are the message IDs that are not throttled, by the reason
// that nobody without a password can fill the log with their lines. An
// ID logged for a connection or request before its password is checked
// belongs in throttledIDs of package observe instead.
var boundedIDs = map[string][]string{
	"logged by Skywave's own work, not for a client": {
		"SW-CONFIG-INVALID", "SW-CONFIG-UNREADABLE", "SW-ROOT-REFUSED", "SW-FILE-LIMIT-LOW", "SW-LANDLOCK-BLOCKED", "SW-LANDLOCK-CONFIG-LINK", "SW-LANDLOCK-FAILED", "SW-LISTEN-FAILED", "SW-SERVE-FAILED", "SW-SHUTDOWN-TIMEOUT",
		"SW-TLS-RELOAD-FAILED", "SW-TLS-CERTIFICATE-EXPIRED", "SW-TLS-CERTIFICATE-EXPIRING", "SW-RELOAD-REJECTED", "SW-SRT-REBIND-FAILED", "SW-HLS-CACHE-FAILED", "SW-HLS-CACHE-NOT-REMOVED",
		"SW-STATE-MISSING", "SW-SYSTEMD-NOTIFY-FAILED", "SW-SYSTEMD-SOCKET-INVALID", "SW-SYSTEMD-WATCHDOG-INVALID",
		"SW-WATCHDOG-PING-FAILED", "SW-WATCHDOG-RECOVERED", "SW-WATCHDOG-STUCK", "SW-EVENT-WEBHOOK-FAILED", "SW-EVENT-WEBHOOK-RETRYING", "SW-EVENT-DROPPED",
		"SW-HTTP3-LISTEN-FAILED", "SW-HTTP3-UDP-BUFFER-SMALL", "SW-HTTP3-ACCEPT-FAILED", "SW-HTTP3-STOP-FAILED", "SW-HTTP3-CLOSE-FAILED", "SW-HTTP3-SHUTDOWN-FAILED",
	},
	"limited where it is logged": {
		"SW-ACCEPT-FAILED", "SW-ACCEPT-RECOVERED", "SW-AUTH-BACKOFF", "SW-CONNECTION-LIMIT", "SW-FLAC-LARGER-BLOCKS", "SW-HLS-CACHE-READ-FAILED", "SW-HLS-FILE-LIMIT", "SW-HTTP3-HANDSHAKE-LIMIT",
	},
	"logged for a source or relay whose password was accepted, or that the configuration names": {
		"SW-DESTINATION-REFUSED", "SW-FALLBACK-FILE-MISMATCH", "SW-FALLBACK-REFUSED", "SW-METADATA-ART-LEFT-OUT", "SW-MOUNT-LIMIT", "SW-RELAY-ART-FAILED", "SW-RELAY-CONNECT-FAILED", "SW-RELAY-FAILED", "SW-RELAY-FIELDS-LEFT-OUT", "SW-ROLL-MISMATCH",
		"SW-SOURCE-ATTACH-FAILED", "SW-SOURCE-BUSY", "SW-SOURCE-CONNECTION-LOST", "SW-SOURCE-DRIFT", "SW-SOURCE-INCOMPATIBLE", "SW-SOURCE-MOUNT-REMOVED",
		"SW-SOURCE-NEW-STREAM", "SW-SOURCE-NO-FRAMES", "SW-SOURCE-PASSTHROUGH", "SW-SOURCE-RELAY-MOUNT", "SW-SOURCE-RESYNC", "SW-SOURCE-SILENCE", "SW-SOURCE-STREAM-REFUSED",
		"SW-SOURCE-TIMEOUT", "SW-SOURCE-TYPE-REFUSED", "SW-SOURCE-UNDERRUN", "SW-SOURCE-UNPACED", "SW-SRT-ACCEPT-FAILED", "SW-SRT-BUFFER-FULL", "SW-SRT-FORMAT-UNKNOWN", "SW-SRT-UNPACED", "SW-ULTRAVOX-KEY-FAILED",
	},
	"logged for an administrator, or held back by the password backoff": {
		"SW-CONFIG-NOT-RESTORED", "SW-CONFIG-SAVE-FAILED", "SW-WEB-KEY-FAILED", "SW-WEB-KEYS-KEPT", "SW-WEB-KEYS-UNUSABLE", "SW-WEB-TOTP-FAILED", "SW-WEB-TOTP-LOCKED", "SW-WEB-TOTP-SECRET-FAILED",
	},
	"logged once for a listener who stayed connected, whose number is limited": {
		"SW-LISTENER-LAGGED", "SW-LISTENER-STALLED",
	},
	"logged only when Skywave or the system fails": {
		"SW-HTTP-PANIC", "SW-LISTENER-SETUP-FAILED", "SW-STATE-FAILED", "SW-WEB-KEY-START-FAILED", "SW-WEB-PAGE-FAILED", "SW-WEB-SESSION-FAILED",
	},
	"logged at level debug, which is off by default": {
		"SW-TLS-HANDSHAKE-FAILED", "SW-HTTP3-CONNECTION-ENDED",
	},
}

// TestLogIDsBounded checks that every message ID used in the code is
// either throttled or in boundedIDs, so that a new line that anyone can
// cause is not left unthrottled unnoticed.
func TestLogIDsBounded(t *testing.T) {
	bounded := make(map[string]bool)
	for _, ids := range boundedIDs {
		for _, id := range ids {
			if bounded[id] {
				t.Errorf("boundedIDs lists %s twice.", id)
			}
			bounded[id] = true
		}
	}
	fset := token.NewFileSet()
	used := make(map[string]bool)
	for _, path := range sourceFiles(t) {
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("could not parse %s: %v", path, err)
		}
		uses, _ := messageIDs(fset, file)
		for _, u := range uses {
			if !used[u.id] && observe.Throttled(u.id) == bounded[u.id] {
				t.Errorf("%s: %s must be in exactly one of throttledIDs of package observe and boundedIDs of this test.", u.pos, u.id)
			}
			used[u.id] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(bounded)) {
		if !used[id] {
			t.Errorf("boundedIDs lists %s, which the code never logs; remove it.", id)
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
