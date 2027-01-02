// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cursorutil_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"testing"

	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/internal/cursorutil"
)

func TestPreorderFor(t *testing.T) {
	const src = `package p

func f() { g(h(1), func() { k() }) }

func g(...any) { print("g") }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	root := inspector.New([]*ast.File{f}).Root()

	// Check against Preorder, both from the root and from each FuncDecl.
	check := func(cur inspector.Cursor) {
		var want, got []inspector.Cursor
		for c := range cur.Preorder((*ast.CallExpr)(nil)) {
			want = append(want, c)
		}
		for call, c := range cursorutil.PreorderFor[*ast.CallExpr](cur) {
			if c.Node() != call {
				t.Errorf("PreorderFor yielded node %v and cursor for %v", call, c.Node())
			}
			got = append(got, c)
		}
		if !slices.Equal(got, want) {
			t.Errorf("PreorderFor(%v) = %v, want %v", cur, got, want)
		}
	}
	check(root)
	for c := range root.Preorder((*ast.FuncDecl)(nil)) {
		check(c)
	}

	// Check that break works.
	n := 0
	for range cursorutil.PreorderFor[*ast.CallExpr](root) {
		n++
		if n == 2 {
			break
		}
	}
	if n != 2 {
		t.Errorf("after break, n = %d, want 2", n)
	}
}
