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

// checkFile runs "skywave check -no-files" on path and fails the test
// with its output if the file is not a valid configuration. The files
// examples name, such as certificates, do not exist here.
func checkFile(t *testing.T, path, describe string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if status := run([]string{"check", "-no-files", "-config", path}, &stdout, &stderr); status != exitOK {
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

// systemdUnit is the unit file shipped in the repository.
const systemdUnit = "contrib/systemd/skywave.service"

// unitSettings returns the settings of a systemd unit file by
// "Section.Key", each with every value it is given, and the text of its
// comment lines.
func unitSettings(unit string) (settings map[string][]string, comments string) {
	settings = make(map[string][]string)
	var c strings.Builder
	section := ""
	for _, line := range strings.Split(unit, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";"):
			c.WriteString(strings.TrimSpace(strings.TrimLeft(line, "#;")))
			c.WriteString("\n")
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			section = strings.Trim(line, "[]")
		default:
			key, value, _ := strings.Cut(line, "=")
			key = section + "." + strings.TrimSpace(key)
			settings[key] = append(settings[key], strings.TrimSpace(value))
		}
	}
	return settings, c.String()
}

// TestSystemdUnitDocumented checks that docs/installation.md points to
// the shipped systemd unit rather than carrying a copy, and that what it
// says about the unit matches the file: the system user, the binary and
// configuration paths, the open-file limit and how to allow ports below
// 1024.
func TestSystemdUnitDocumented(t *testing.T) {
	unit, err := os.ReadFile(filepath.Join(repoRoot, systemdUnit))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile(filepath.Join(repoRoot, "docs", "installation.md"))
	if err != nil {
		t.Fatal(err)
	}
	docs := string(doc)
	settings, comments := unitSettings(string(unit))
	one := func(key string) string {
		t.Helper()
		v := settings[key]
		if len(v) != 1 {
			t.Fatalf("%s sets %s %d times, want once", systemdUnit, key, len(v))
		}
		return v[0]
	}

	if !strings.Contains(docs, "sudo install -m 0644 "+systemdUnit+" /etc/systemd/system/skywave.service") {
		t.Errorf("docs/installation.md does not tell readers to install %s.", systemdUnit)
	}
	if strings.Contains(docs, "ExecStart=") || strings.Contains(docs, "```ini") {
		t.Errorf("docs/installation.md carries its own copy of a unit; point to %s instead.", systemdUnit)
	}

	if _, ok := settings["Service.DynamicUser"]; ok {
		t.Errorf("%s sets DynamicUser; it runs as the system user skywave.", systemdUnit)
	}
	if _, ok := settings["Service.LoadCredential"]; ok {
		t.Errorf("%s sets LoadCredential; Skywave reads /etc/skywave, which belongs to the user skywave, itself.", systemdUnit)
	}
	if one("Service.User") != "skywave" || one("Service.Group") != "skywave" {
		t.Errorf("%s does not set User=skywave and Group=skywave.", systemdUnit)
	}
	sysusers, err := os.ReadFile(filepath.Join(repoRoot, "contrib", "systemd", "skywave.sysusers"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sysusers), "\nu skywave ") {
		t.Errorf("contrib/systemd/skywave.sysusers does not create the user skywave.")
	}
	if !strings.Contains(docs, "sudo install -D -m 0644 contrib/systemd/skywave.sysusers /etc/sysusers.d/skywave.conf") {
		t.Errorf("docs/installation.md does not tell readers to install contrib/systemd/skywave.sysusers.")
	}
	if strings.Contains(docs, "useradd") {
		t.Errorf("docs/installation.md tells readers to run useradd; the sysusers.d entry creates the user.")
	}
	exec := strings.Fields(one("Service.ExecStart"))
	if len(exec) != 4 || exec[1] != "serve" || exec[2] != "-config" {
		t.Fatalf("%s runs %q, want BINARY serve -config FILE", systemdUnit, exec)
	}
	config := exec[3]
	if want := "Install the binary as " + exec[0] + " and the configuration as " + config + "."; !strings.Contains(docs, want) {
		t.Errorf("docs/installation.md does not say %q, which is where the unit expects them.", want)
	}
	if want := "sets the open-file limit (LimitNOFILE) to " + one("Service.LimitNOFILE") + "."; !strings.Contains(docs, want) {
		t.Errorf("docs/installation.md does not say %q.", want)
	}

	if got := settings["Service.CapabilityBoundingSet"]; len(got) != 1 || got[0] != "" {
		t.Errorf("%s sets CapabilityBoundingSet to %q, want it empty", systemdUnit, got)
	}
	for _, line := range []string{"AmbientCapabilities=CAP_NET_BIND_SERVICE", "CapabilityBoundingSet=CAP_NET_BIND_SERVICE"} {
		if !strings.Contains(comments, line+"\n") {
			t.Errorf("the comment in %s does not give the line %s for ports below 1024.", systemdUnit, line)
		}
		if !strings.Contains(docs, line) {
			t.Errorf("docs/installation.md does not give the line %s for ports below 1024.", line)
		}
	}
	if one("Service.PrivateUsers") != "true" {
		t.Errorf("%s does not set PrivateUsers=true.", systemdUnit)
	}
	for _, where := range []struct{ name, text string }{{"the comment in " + systemdUnit, comments}, {"docs/installation.md", docs}} {
		if !strings.Contains(where.text, "delete the PrivateUsers=true line") {
			t.Errorf("%s does not say to delete the PrivateUsers=true line for ports below 1024.", where.name)
		}
	}
	if _, ok := settings["Service.RootDirectory"]; ok {
		t.Errorf("%s sets RootDirectory; docs/installation.md describes it as an option the unit does not use.", systemdUnit)
	}
}

func TestUnitSettings(t *testing.T) {
	unit := "# a comment\n[Unit]\nDescription=x\n\n[Service]\n; other comment\nSystemCallFilter=@a\nSystemCallFilter=~@b\nCapabilityBoundingSet=\n"
	settings, comments := unitSettings(unit)
	if got := settings["Service.SystemCallFilter"]; len(got) != 2 || got[0] != "@a" || got[1] != "~@b" {
		t.Errorf("SystemCallFilter = %q", got)
	}
	if got := settings["Service.CapabilityBoundingSet"]; len(got) != 1 || got[0] != "" {
		t.Errorf("CapabilityBoundingSet = %q", got)
	}
	if settings["Unit.Description"][0] != "x" || comments != "a comment\nother comment\n" {
		t.Errorf("settings = %v, comments = %q", settings, comments)
	}
}
