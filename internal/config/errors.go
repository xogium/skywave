// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package config

import (
	"fmt"
	"strings"
)

// Problem is one thing wrong with a configuration file.
type Problem struct {
	// File is the name of the configuration file.
	File string
	// Line and Column locate the problem, counting from 1. Both are 0
	// when the problem has no position in the file, for example a
	// missing key.
	Line, Column int
	// Key is the dotted key the problem concerns, such as
	// server.listen, or empty when it concerns the whole document.
	Key string
	// Message is a complete sentence describing the problem.
	Message string
}

// String formats the problem as file:line:column: message.
func (p Problem) String() string {
	if p.Line > 0 {
		return fmt.Sprintf("%s:%d:%d: %s", p.File, p.Line, p.Column, p.Message)
	}
	return fmt.Sprintf("%s: %s", p.File, p.Message)
}

// Error reports every problem found in a configuration file.
type Error struct {
	// Problems lists the problems in the order they appear in the file,
	// followed by problems that have no position.
	Problems []Problem
}

// Error lists every problem, one per line, after a summary sentence.
func (e *Error) Error() string {
	var b strings.Builder
	if len(e.Problems) == 1 {
		b.WriteString("the configuration has 1 problem:")
	} else {
		fmt.Fprintf(&b, "the configuration has %d problems:", len(e.Problems))
	}
	for _, p := range e.Problems {
		b.WriteString("\n")
		b.WriteString(p.String())
	}
	return b.String()
}
