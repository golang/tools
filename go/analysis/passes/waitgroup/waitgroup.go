// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package waitgroup defines an Analyzer that detects simple misuses
// of sync.WaitGroup.
package waitgroup

import (
	_ "embed"
	"go/ast"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/types/typeutil"
	"golang.org/x/tools/internal/analysis/analyzerutil"
	"golang.org/x/tools/internal/cursorutil"
	"golang.org/x/tools/internal/typesinternal"
)

//go:embed doc.go
var doc string

var Analyzer = &analysis.Analyzer{
	Name:     "waitgroup",
	Doc:      analyzerutil.MustExtractDoc(doc, "waitgroup"),
	URL:      "https://pkg.go.dev/golang.org/x/tools/go/analysis/passes/waitgroup",
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	if !typesinternal.Imports(pass.Pkg, "sync") {
		return nil, nil // doesn't directly import sync
	}

	inspect := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	for call, curCall := range cursorutil.PreorderFor[*ast.CallExpr](inspect.Root()) {
		obj := typeutil.Callee(pass.TypesInfo, call)
		if typesinternal.IsMethodNamed(obj, "sync", "WaitGroup", "Add") &&
			hasParentEdges(curCall, wantEdges) {
			pass.Reportf(call.Lparen, "WaitGroup.Add called from inside new goroutine")
		}
	}

	return nil, nil
}

// wantEdges is the sequence of parent edges, innermost first,
// from the call to Add up to the go statement in this pattern:
//
//	go func() {
//	   wg.Add(1)
//	   ...
//	}()
var wantEdges = []parentEdge{
	{edge.ExprStmt_X, -1},
	{edge.BlockStmt_List, 0}, // ExprStmt must be Block's first stmt
	{edge.FuncLit_Body, -1},
	{edge.CallExpr_Fun, -1},
	{edge.GoStmt_Call, -1},
}

// A parentEdge is a result of [inspector.Cursor.ParentEdge].
type parentEdge struct {
	kind  edge.Kind
	index int // -1 if the field is not a slice
}

// hasParentEdges reports whether the parent edges of cur,
// innermost first, are edges.
func hasParentEdges(cur inspector.Cursor, edges []parentEdge) bool {
	// TODO(adonovan): the inspector could implement this for us.
	for _, want := range edges {
		if kind, index := cur.ParentEdge(); kind != want.kind || index != want.index {
			return false
		}
		cur = cur.Parent()
	}
	return true
}
