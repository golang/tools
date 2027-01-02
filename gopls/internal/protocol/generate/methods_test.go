// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "testing"

func TestShortDoc(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"First sentence. Second sentence.", "First sentence."},
		{"Does this work? Yes it does!", "Does this work?"},
		{"Summary line\n\nSecond paragraph.", "Summary line."},
		{"Uses (e.g. foo) in LSP 3.18.0 for protocol.Range. Next.", "Uses (e.g. foo) in LSP 3.18.0 for protocol.Range."},
		{"A {@link Command command} for {@linkcode Foo `bar`} and {@link\n\tBaz baz}.", "A command for bar and baz."},
		{"@since 3.18.0", ""},
		{"@since 3.18.0\n\nActual description.\n@deprecated", "Actual description."},
		{commentToDoc("// Foo handles bar.\n//\n// Extra details."), "Foo handles bar."},
	}

	for _, tc := range tests {
		if got := shortDoc(tc.in); got != tc.want {
			t.Errorf("shortDoc(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
