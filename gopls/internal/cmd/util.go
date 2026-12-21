// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"fmt"
	"strings"
)

// extractContext returns the lines of content surrounding the span s, including
// contextLines-1 lines before the start line and after the end line (so
// contextLines == 1 returns only the lines covered by s).
func extractContext(content []byte, s span, contextLines int) string {
	if contextLines <= 0 {
		return ""
	}
	lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	startLine := max(1, s.Start().Line()-(contextLines-1))
	endLine := min(len(lines), s.End().Line()+contextLines-1)
	if startLine > endLine || startLine > len(lines) {
		return ""
	}
	return strings.Join(lines[startLine-1:endLine], "\n")
}

// printContext prints context (the result of a call to [extractContext]) one
// numbered line at a time, each prefixed by indent, and followed by a blank
// line. If context is empty, it prints nothing.
func printContext(s span, context string, contextLines int, indent string) {
	if contextLines <= 0 || context == "" {
		return
	}
	startLine := max(1, s.Start().Line()-(contextLines-1))
	for i, line := range strings.Split(context, "\n") {
		fmt.Printf("%s%d: %s\n", indent, startLine+i, line)
	}
	fmt.Println()
}
