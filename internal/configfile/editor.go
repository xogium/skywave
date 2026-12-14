// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package configfile

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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
	return cfg, nil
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
