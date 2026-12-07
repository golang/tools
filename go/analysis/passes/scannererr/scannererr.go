// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package scannererr

import (
	_ "embed"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/internal/analysis/analyzerutil"
	typeindexanalyzer "golang.org/x/tools/internal/analysis/typeindex"
	"golang.org/x/tools/internal/moreiters"
	"golang.org/x/tools/internal/typesinternal"
	"golang.org/x/tools/internal/typesinternal/typeindex"
)

//go:embed doc.go
var doc string

var Analyzer = &analysis.Analyzer{
	Name:     "scannererr",
	Doc:      analyzerutil.MustExtractDoc(doc, "scannererr"),
	URL:      "https://pkg.go.dev/golang.org/x/tools/go/analysis/passes/scannererr",
	Requires: []*analysis.Analyzer{inspect.Analyzer, typeindexanalyzer.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	var (
		index = pass.ResultOf[typeindexanalyzer.Analyzer].(*typeindex.Index)
		info  = pass.TypesInfo
	)

callLoop:
	for curCall := range index.Calls(index.Object("bufio", "NewScanner")) {
		// If NewScanner's reader operand is infallible (such
		// as strings.Reader, bytes.Reader, or bytes.Buffer),
		// disregard it. (Scanning can still fail if a token
		// or line is longer than the internal buffer, but
		// that's much less common than an I/O error).
		tArg := info.TypeOf(curCall.Node().(*ast.CallExpr).Args[0])
		if typesinternal.IsPointerToNamed(tArg, "bytes", "Buffer", "Reader") ||
			typesinternal.IsPointerToNamed(tArg, "strings", "Reader") {
			continue
		}

		// TODO(adonovan): factor this common pattern.
		var lhs ast.Expr
		switch ek, idx := curCall.ParentEdge(); ek {
		case edge.ValueSpec_Values:
			// var sc = bufio.NewScanner(...)
			curName := curCall.Parent().ChildAt(edge.ValueSpec_Names, idx)
			lhs = curName.Node().(*ast.Ident)
		case edge.AssignStmt_Rhs:
			// sc := bufio.NewScanner(...)   (or '=')
			curLhs := curCall.Parent().ChildAt(edge.AssignStmt_Lhs, idx)
			lhs = curLhs.Node().(ast.Expr)
		}
		id, ok := lhs.(*ast.Ident)
		if !ok {
			continue
		}
		sc, ok := info.ObjectOf(id).(*types.Var)
		if !ok {
			continue
		}
		// Have: sc := bufio.NewScanner(...)

		// Check all uses of the var sc.
		scanLoop := token.NoPos // position of sc.Scan() call within a loop
		for curUse := range index.Uses(sc) {
			// If the var sc is used in a context other than sc.Method(...),
			// assume conservatively that it may escape, and reject this candidate.
			if curUse.ParentEdgeKind() != edge.SelectorExpr_X ||
				curUse.Parent().ParentEdgeKind() != edge.CallExpr_Fun {
				continue callLoop
			}

			switch curUse.Parent().Node().(*ast.SelectorExpr).Sel.Name {
			case "Err":
				// If the sc.Err method is called anywhere, reject this candidate.
				continue callLoop
			case "Scan":
				// The Scan call must be in a loop that intervenes the declaration of sc.
				if curLoop, ok := moreiters.First(curUse.Enclosing((*ast.RangeStmt)(nil), (*ast.ForStmt)(nil))); ok {
					if curLoop.Node().Pos() > sc.Pos() {
						scanLoop = curUse.Node().Pos()
					}
				}
			}
		}
		if !scanLoop.IsValid() {
			continue
		}

		pass.Report(analysis.Diagnostic{
			Pos: curCall.Node().Pos(),
			End: curCall.Node().End(),
			Message: fmt.Sprintf("bufio.Scanner %q is used in Scan loop at line %d without final check of %s.Err()",
				sc.Name(), pass.Fset.Position(scanLoop).Line, sc.Name()),
		})
	}

	return nil, nil
}
