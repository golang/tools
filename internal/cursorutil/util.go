// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package cursorutil provides utility functions for working with [inspector.Cursor].
//
// It should create no additional dependencies beyond those of Cursor
// itself, so that functions can be promoted to the public API of
// Cursor in due course.
package cursorutil

import (
	"go/ast"
	"iter"

	"golang.org/x/tools/go/ast/inspector"
	// no dependencies other than those of Cursor!
)

// EnclosingFile returns the Cursor for the enclosing File.
//
// TODO(adonovan): promote to Cursor.EnclosingFile method.
func EnclosingFile(cur inspector.Cursor) inspector.Cursor {
	// TODO(adonovan): optimize.
	for cur := range cur.Enclosing((*ast.File)(nil)) {
		return cur
	}
	panic("unreachable")
}

// FirstEnclosing returns the first value from [cursor.Enclosing] as
// both a designated type and a [inspector.Cursor] pointing to it.
// N must be a pointer-to-struct type that implements [ast.Node].
//
// It returns the zero value if it is not found.
//
// A common usage is:
//
//	call, callCur := cursorutil.FirstEnclosing[*ast.CallExpr](cur)
//	if call == nil {
//		// Not Found
//	}
func FirstEnclosing[N interface {
	*S
	ast.Node
}, S any](cur inspector.Cursor) (N, inspector.Cursor) {
	var typ N
	for cur := range cur.Enclosing(typ) {
		return cur.Node().(N), cur
	}
	return typ, inspector.Cursor{}
}

// PreorderFor returns an iterator over the nodes of type N in the
// subtree rooted at cur, in depth-first order. It yields each node
// both as a value of type N and as a [inspector.Cursor] for it.
// N must be a pointer-to-struct type that implements [ast.Node].
//
// It is equivalent to cur.Preorder((N)(nil)) followed by a type
// assertion of each Cursor's Node to N, but more convenient:
//
//	for call := range cursorutil.PreorderFor[*ast.CallExpr](cur) { ... }
//	for call, curCall := range cursorutil.PreorderFor[*ast.CallExpr](cur) { ... }
//
// TODO(adonovan): replace by a generic method Cursor.PreorderFor
// once x/tools can use generic methods (go1.27).
func PreorderFor[N interface {
	*S
	ast.Node
}, S any](cur inspector.Cursor) iter.Seq2[N, inspector.Cursor] {
	// PreorderFor does nothing but return the iterator closure,
	// so that it is cheap enough to inline; see [inspector.Cursor.Preorder].
	return func(yield func(N, inspector.Cursor) bool) {
		for cur := range cur.Preorder((N)(nil)) {
			if !yield(cur.Node().(N), cur) {
				break
			}
		}
	}
}
