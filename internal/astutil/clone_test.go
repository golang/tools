// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package astutil_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"sync"
	"testing"

	"golang.org/x/tools/internal/astutil"
)

const testSrc = `package p
import "fmt"
// doc comment
func f(x int) int {
	var z = x + 1
	if z > 0 {
		fmt.Println(z)
	}
	return z
}
`

func mustParseFile(t *testing.T, mode parser.Mode) *ast.File {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "p.go", testSrc, mode)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestCloneNode(t *testing.T) {
	if got := astutil.CloneNode[ast.Expr](nil); got != nil {
		t.Errorf("CloneNode[ast.Expr](nil) = %v, want nil", got)
	}
	if got := astutil.CloneNode((*ast.Ident)(nil)); got != nil {
		t.Errorf("CloneNode((*ast.Ident)(nil)) = %v, want nil", got)
	}

	resolved := mustParseFile(t, parser.ParseComments)
	unresolved := mustParseFile(t, parser.ParseComments|parser.SkipObjectResolution)

	// CloneNode strips Scope, Unresolved, and Ident.Obj while preserving all
	// other fields (including comments).
	cloned := astutil.CloneNode(resolved)
	if !reflect.DeepEqual(cloned, unresolved) {
		t.Errorf("CloneNode(resolved) != unresolved file")
	}

	// Mutating the clone must not affect the original.
	cloned.Name.Name = "q"
	cloned.Decls[1].(*ast.FuncDecl).Doc = nil
	cloned.Decls[0] = nil
	if resolved.Name.Name != "p" || resolved.Decls[1].(*ast.FuncDecl).Doc == nil || resolved.Decls[0] == nil {
		t.Errorf("mutating clone modified original file")
	}

	// Nil vs empty slices are preserved.
	if got := astutil.CloneNode(&ast.CallExpr{Fun: ast.NewIdent("f"), Args: nil}); got.Args != nil {
		t.Errorf("CloneNode turned nil slice into non-nil")
	}
	if got := astutil.CloneNode(&ast.CallExpr{Fun: ast.NewIdent("f"), Args: []ast.Expr{}}); got.Args == nil {
		t.Errorf("CloneNode turned empty slice into nil")
	}
}

func TestEqual(t *testing.T) {
	sameName := func(x, y *ast.Ident) bool { return x.Name == y.Name }

	if !astutil.Equal(nil, nil, sameName) {
		t.Errorf("Equal(nil, nil) = false, want true")
	}
	if astutil.Equal(nil, ast.NewIdent("a"), sameName) {
		t.Errorf("Equal(nil, Ident) = true, want false")
	}

	resolved := mustParseFile(t, parser.ParseComments)
	unresolved := mustParseFile(t, parser.ParseComments|parser.SkipObjectResolution)
	noComments := mustParseFile(t, parser.SkipObjectResolution)

	if !astutil.Equal(resolved, unresolved, sameName) {
		t.Errorf("Equal(resolved, unresolved) = false, want true")
	}
	if !astutil.Equal(unresolved, noComments, sameName) {
		t.Errorf("Equal(with comments, without comments) = false, want true")
	}

	// Nil vs non-nil *ast.CommentGroup is ignored on non-File nodes too.
	clonedFunc := astutil.CloneNode(unresolved.Decls[1].(*ast.FuncDecl))
	clonedFunc.Doc = nil
	if !astutil.Equal(unresolved.Decls[1], clonedFunc, sameName) {
		t.Errorf("Equal(FuncDecl with Doc, FuncDecl without Doc) = false, want true")
	}

	// Identifier mismatch propagates from identical.
	if astutil.Equal(ast.NewIdent("a"), ast.NewIdent("b"), sameName) {
		t.Errorf("Equal(a, b) = true, want false")
	}

	// Position numeric values are ignored, but validity (zero vs non-zero) matters.
	callA := &ast.CallExpr{Fun: ast.NewIdent("f"), Lparen: 1, Rparen: 2}
	callB := &ast.CallExpr{Fun: ast.NewIdent("f"), Lparen: 10, Rparen: 20}
	if !astutil.Equal(callA, callB, sameName) {
		t.Errorf("Equal(different valid Pos) = false, want true")
	}
	callVariadic := &ast.CallExpr{Fun: ast.NewIdent("f"), Lparen: 1, Ellipsis: 2, Rparen: 3}
	if astutil.Equal(callA, callVariadic, sameName) {
		t.Errorf("Equal(non-variadic, variadic) = true, want false")
	}

	// Nil slice is not equal to empty slice.
	callEmpty := &ast.CallExpr{Fun: ast.NewIdent("f"), Lparen: 1, Rparen: 2, Args: []ast.Expr{}}
	if astutil.Equal(callA, callEmpty, sameName) {
		t.Errorf("Equal(nil Args, empty Args) = true, want false")
	}
}

func TestCloneAndEqualConcurrentObjectResolution(t *testing.T) {
	file := mustParseFile(t, parser.ParseComments|parser.SkipObjectResolution)
	sameName := func(x, y *ast.Ident) bool { return x.Name == y.Name }

	var idents []*ast.Ident
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			idents = append(idents, id)
		}
		return true
	})

	started := make(chan struct{})
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		close(started)
		for {
			file.Scope = new(ast.Scope)
			file.Unresolved = idents
			for _, id := range idents {
				id.Obj = new(ast.Object)
			}
			select {
			case <-done:
				return
			default:
			}
		}
	})

	<-started
	for range 20 {
		cloned := astutil.CloneNode(file)
		if !astutil.Equal(file, cloned, sameName) {
			t.Errorf("Equal(file, cloned) = false, want true")
		}
		if !astutil.Equal(cloned, file, sameName) {
			t.Errorf("Equal(cloned, file) = false, want true")
		}
	}
	close(done)
	wg.Wait()
}
