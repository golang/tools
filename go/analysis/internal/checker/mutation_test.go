// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package checker_test

import (
	"go/ast"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/internal/testenv"
)

// TestSyntaxMutation tests the syntax mutation sanity check: Analyze
// fails if an analyzer modifies the syntax trees of an initial package.
func TestSyntaxMutation(t *testing.T) {
	testenv.NeedsGoPackages(t)

	for _, test := range []struct {
		name        string
		mutate      bool
		sanityCheck bool
		want        string // expected error, or "" for success
	}{
		{"no mutation", false, true, ""},
		{"mutation", true, true, "syntax trees of package errors were mutated during analysis"},
		{"mutation without sanity check", true, false, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Load the package anew each time, as the analyzer may modify it.
			cfg := &packages.Config{Mode: packages.LoadAllSyntax}
			initial, err := packages.Load(cfg, "errors")
			if err != nil {
				t.Fatal(err)
			}

			// The analyzer optionally removes the doc comment of each function.
			a := &analysis.Analyzer{
				Name: "a",
				Doc:  "doc",
				Run: func(pass *analysis.Pass) (any, error) {
					for _, file := range pass.Files {
						for _, decl := range file.Decls {
							if decl, ok := decl.(*ast.FuncDecl); ok && test.mutate {
								decl.Doc = nil
							}
						}
					}
					return nil, nil
				},
			}
			opts := &checker.Options{SanityCheck: test.sanityCheck}
			var got string
			if _, err := checker.Analyze([]*analysis.Analyzer{a}, initial, opts); err != nil {
				got = err.Error()
			}
			if got != test.want {
				t.Errorf("got error %q, want %q", got, test.want)
			}
		})
	}
}
