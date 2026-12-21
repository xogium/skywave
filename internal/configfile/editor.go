// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package configfile

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/xogium/skywave/internal/config"
)

// ErrChanged is returned by Replace and Editor.Save when the file is no
// longer the one the changes were made to.
var ErrChanged = errors.New("the configuration file was changed meanwhile")

// Editor changes the configuration file of a running server.
type Editor struct {
	path  string
	check func(*config.Config) []error
	// mu makes saves take turns, so that each replaces the file it
	// compared and a rejected one puts back what it found.
	mu sync.Mutex
}

// NewEditor returns an Editor of the file at path. check returns what
// would stop a server with a valid configuration from using the files it
// names.
func NewEditor(path string, check func(*config.Config) []error) *Editor {
	return &Editor{path: path, check: check}
}

// Snapshot is the file as it was when it was read.
type Snapshot struct {
	// Document is the file's text, to be edited.
	Document *Document
	// Config is what the file says.
	Config *config.Config
	// Version names this state of the file.
	Version string
}

// Path returns the file's path.
func (e *Editor) Path() string { return e.path }

// Writable returns why the file cannot be replaced, or nil.
func (e *Editor) Writable() error { return Writable(e.path) }

// Load reads the file. A file that Skywave would not accept is an error,
// a *config.Error when it can be read.
func (e *Editor) Load() (*Snapshot, error) {
	data, err := Read(e.path)
	if err != nil {
		return nil, err
	}
	cfg, err := config.ParseFile(e.path, data)
	if err != nil {
		return nil, err
	}
	doc, err := Parse(data)
	if err != nil {
		return nil, err
	}
	return &Snapshot{Document: doc, Config: cfg, Version: version(data)}, nil
}

// version returns the Version of a file that holds data.
func version(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Check returns every problem that would stop a running server from
// using doc as its configuration, apart from addresses it cannot listen
// on, each with a full sentence as its message. It opens the files doc
// names, and a problem may quote them, so someone who has not confirmed
// who they are gets CheckValues instead.
func (e *Editor) Check(doc *Document) []config.Problem {
	cfg, problems := e.checkValues(doc)
	if cfg == nil {
		return problems
	}
	for _, err := range e.check(cfg) {
		problems = append(problems, config.Problem{Message: fmt.Sprintf("A file cannot be used: %v.", err)})
	}
	return problems
}

// CheckValues does what Check does without opening any file doc names.
func (e *Editor) CheckValues(doc *Document) []config.Problem {
	_, problems := e.checkValues(doc)
	return problems
}

// checkValues returns the configuration doc holds, or its problems.
func (e *Editor) checkValues(doc *Document) (*config.Config, []config.Problem) {
	cfg, err := config.ParseFile(e.path, doc.data)
	var invalid *config.Error
	if errors.As(err, &invalid) {
		return nil, invalid.Problems
	}
	if err != nil {
		return nil, []config.Problem{{Message: fmt.Sprintf("The configuration cannot be used: %v.", err)}}
	}
	if problems := e.outside(cfg); len(problems) > 0 {
		return nil, problems
	}
	return cfg, nil
}

// audioKeys are the names of the settings that name audio files, which
// may be anywhere: a library of music, for one, is rarely beside the
// configuration.
var audioKeys = []string{"fallback_file", "preroll_file", "postroll_file", "midroll_files"}

// outside returns a problem for every file that cfg names where the
// file at e's path does not name it under the same setting: one that
// another of its settings names, any file other than audio outside the
// configuration's directory, and a relay password sent to a host it was
// not sent to before. It also returns one for the headers of an event
// webhook, which can hold credentials and which the web admin never
// shows, sent to a host they were not sent to before. Skywave sends the
// relay password to the relay's host and shows the first lines of a
// users file that it cannot use, so a password alone must not be able
// to point them at any file the server can read, such as its own
// environment, another program's secrets or another setting's password,
// nor send a relay's password or a webhook's headers elsewhere. A file that the configuration already names under the
// same setting stays allowed, so that an edit elsewhere does not fail.
func (e *Editor) outside(cfg *config.Config) []config.Problem {
	pairs := map[config.NamedFile]bool{}
	var named namedFiles
	relays := map[[2]string]bool{}
	hooks := map[[2]string]bool{}
	if data, err := Read(e.path); err == nil {
		if old, err := config.ParseFile(e.path, data); err == nil {
			for _, f := range old.Files() {
				pairs[f] = true
				named.add(f)
			}
			for _, m := range old.Mounts {
				if m.RelayPasswordFile != "" {
					relays[[2]string{m.RelayPasswordFile, relayOrigin(m.RelayURL)}] = true
				}
			}
			for _, w := range old.EventWebhooks {
				if len(w.Headers) > 0 {
					hooks[[2]string{headerKey(w.Headers), relayOrigin(w.URL)}] = true
				}
			}
		}
	}
	home, err := filepath.Abs(filepath.Dir(e.path))
	if err != nil {
		return nil
	}
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	var problems []config.Problem
	for _, f := range cfg.Files() {
		if pairs[f] {
			continue
		}
		if keys := named.keys(f.Path); len(keys) > 0 {
			if !slices.Contains(keys, f.Key) {
				problems = append(problems, config.Problem{File: e.path, Message: fmt.Sprintf("%s names %s, which %s names already. The web admin cannot name a file that another setting names, so that it cannot make Skywave send or show that setting's file; name it in the configuration file itself.", sentenceStart(f.Key), f.Path, keys[0])})
			}
			continue
		}
		if slices.Contains(audioKeys, f.Setting) {
			continue
		}
		if p := resolve(f.Path); !strings.HasPrefix(p, home+string(filepath.Separator)) {
			problems = append(problems, config.Problem{File: e.path, Message: fmt.Sprintf("%s names %s, which is outside the configuration's directory %s. A file other than audio that the web admin names must be in that directory or below it, so that the web admin cannot make Skywave send or show another file; name a file elsewhere in the configuration file itself.", sentenceStart(f.Key), f.Path, home)})
		}
	}
	for _, m := range cfg.Mounts {
		if m.RelayPasswordFile != "" && !relays[[2]string{m.RelayPasswordFile, relayOrigin(m.RelayURL)}] {
			problems = append(problems, config.Problem{File: e.path, Message: fmt.Sprintf("Mount %s would send the password in %s to %s, where the configuration file does not send it. The web admin cannot send a relay's password to another server; set relay_url and relay_password_file together in the configuration file itself.", m.Path, m.RelayPasswordFile, relayOrigin(m.RelayURL))})
		}
	}
	for _, w := range cfg.EventWebhooks {
		if len(w.Headers) > 0 && !hooks[[2]string{headerKey(w.Headers), relayOrigin(w.URL)}] {
			problems = append(problems, config.Problem{File: e.path, Message: fmt.Sprintf("The event webhook at %s would send its headers to %s, where the configuration file does not send them. The web admin cannot send a webhook's headers, which can hold credentials, to another server; change the url of a webhook that has headers in the configuration file itself.", w.URL, relayOrigin(w.URL))})
		}
	}
	return problems
}

// namedFiles holds the files that a configuration names and the settings
// that name each. A file is the same under another spelling of its name:
// one that links lead from, one in another letter case where the file
// system takes both, or a hard link.
type namedFiles []namedFile

type namedFile struct {
	// name is the file's name after every link, and info identifies the
	// file itself; info is nil when there is none.
	name string
	info os.FileInfo
	key  string
}

// add adds the file f.
func (n *namedFiles) add(f config.NamedFile) {
	*n = append(*n, newNamedFile(f.Path, f.Key))
}

// newNamedFile returns the file at path, which the setting key names.
func newNamedFile(path, key string) namedFile {
	info, err := os.Stat(path)
	if err != nil {
		info = nil
	}
	return namedFile{name: resolve(path), info: info, key: key}
}

// keys returns the settings that name the file at path.
func (n namedFiles) keys(path string) []string {
	f := newNamedFile(path, "")
	var keys []string
	for _, o := range n {
		if o.name == f.name || o.info != nil && f.info != nil && os.SameFile(o.info, f.info) {
			keys = append(keys, o.key)
		}
	}
	return keys
}

// headerKey returns the headers of an event webhook as one string, the
// same for the same names and values in any order.
func headerKey(headers map[string]string) string {
	lines := make([]string, 0, len(headers))
	for name, value := range headers {
		lines = append(lines, name+"\x00"+value)
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// relayOrigin returns the scheme, host and port of a relay_url or a
// webhook's url, which together say where its password or headers go,
// or the URL itself when it cannot be parsed.
func relayOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// resolve returns the name that p leads to after every link, for as
// much of p as exists.
func resolve(p string) string {
	p = filepath.Clean(p)
	rest := ""
	for {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Join(p, rest)
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// sentenceStart returns the name of a file setting, as Files gives it,
// fit to start a sentence.
func sentenceStart(key string) string {
	if rest, ok := strings.CutPrefix(key, "the "); ok {
		return "The " + rest
	}
	return "The setting " + key
}

// Save puts doc in the file and calls apply, which makes the server use
// it. It returns ErrChanged, with nothing written, unless the file is
// still at version base. When apply fails, the file is put back as it was and
// apply's error is returned.
func (e *Editor) Save(base string, doc *Document, apply func() error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	old, err := Read(e.path)
	if err != nil {
		return err
	}
	if version(old) != base {
		return ErrChanged
	}
	if err := Replace(e.path, old, doc.data); err != nil {
		return err
	}
	if err := apply(); err != nil {
		return errors.Join(err, e.restore(old, doc.data))
	}
	return nil
}

// restore puts old back in the file, unless someone else has changed it
// since it was given written.
func (e *Editor) restore(old, written []byte) error {
	if err := Replace(e.path, written, old); err != nil && !errors.Is(err, ErrChanged) {
		return &RestoreError{Err: err}
	}
	return nil
}

// RestoreError reports that a configuration the server did not accept is
// still in the file.
type RestoreError struct{ Err error }

// Error says what went wrong.
func (e *RestoreError) Error() string {
	return fmt.Sprintf("the configuration file could not be put back as it was: %v", e.Err)
}

// Unwrap returns the underlying error.
func (e *RestoreError) Unwrap() error { return e.Err }
