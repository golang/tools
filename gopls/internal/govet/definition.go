// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package govet

import (
	"context"
	"errors"
	"go/token"
	"slices"

	"golang.org/x/tools/gopls/internal/cache"
	"golang.org/x/tools/gopls/internal/cache/metadata"
	"golang.org/x/tools/gopls/internal/file"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/util/vetfile"
	"golang.org/x/tools/internal/event"
)

// Definition handles the textDocument/definition request for go.vet files.
func Definition(ctx context.Context, snapshot *cache.Snapshot, fh file.Handle, rng protocol.Range) ([]protocol.Location, error) {
	ctx, done := event.Start(ctx, "govet.Definition")
	defer done()

	pv, err := snapshot.ParseVet(ctx, fh)
	if err != nil {
		return nil, err
	}
	if pv.File == nil { // syntax errors
		return nil, nil
	}

	// Find the package path and symbol under rng.
	var pkgPath, symbol string
	{
		startOffset, endOffset, err := pv.Mapper.RangeOffsets(rng)
		if err != nil {
			return nil, err
		}

		// TODO(hxjiang): extract a helper to find the enclosing [vetfile.Decl]
		// once other go.vet features (e.g. hover, references) need it.
		//
		// Decls are in strictly ascending, non-overlapping byte order.
		i, ok := slices.BinarySearchFunc(pv.File.Decls, startOffset, func(d *vetfile.Decl, offset int) int {
			if d.Syntax.End.Byte < offset {
				return -1
			}
			if d.Syntax.Start.Byte > offset {
				return +1
			}
			return 0
		})
		if !ok { // no enclosing declaration
			return nil, nil
		}
		enclosing := pv.File.Decls[i]
		if enclosing.Name != "" { // disable by analyzer name (no Go symbol)
			return nil, nil
		}
		scopeIdx := 1
		if enclosing.Syntax.InBlock {
			scopeIdx = 0
		}
		refIdx := scopeIdx + 1
		refStart, refEnd, err := tokenSpan(pv.Mapper.Content, enclosing.Syntax, refIdx, refIdx+1)
		if err != nil {
			return nil, err
		}
		// Only the qualified pkg.Var token has a static Go declaration;
		// suite member names (e.g. pkg.Suite[a, b]) are Analyzer.Name values
		// determined at runtime and cannot be reliably located statically.
		if !(refStart <= startOffset && endOffset <= refEnd) {
			return nil, nil
		}
		pkgPath, symbol = enclosing.Var.PkgPath, enclosing.Var.Name
	}

	mp, err := snapshot.NarrowestMetadataForPath(ctx, metadata.PackagePath(pkgPath))
	if err != nil {
		if errors.Is(err, cache.ErrNoPackageMetadata) {
			// The package is not in the workspace metadata graph (e.g., an
			// external analyzer package not imported by any Go file, or a
			// missing dependency). Treat it as unresolved for now.
			// TODO(golang/go#82464): load unimported analyzer packages on
			// demand, and consider returning err once go.vet files are enabled
			// by default.
			return nil, nil
		}
		return nil, err
	}
	if mp.ForTest != "" || mp.Name == "main" { // test-only or non-importable package
		return nil, nil
	}

	pkgs, err := snapshot.TypeCheck(ctx, mp.ID)
	if err != nil {
		return nil, err
	}
	pkg := pkgs[0]
	obj := pkg.Types().Scope().Lookup(symbol)
	if obj == nil || !obj.Pos().IsValid() { // unresolved or predeclared (e.g. unsafe.Sizeof)
		return nil, nil
	}

	pos := obj.Pos()
	pgf, err := pkg.FileEnclosing(pos)
	if err != nil {
		return nil, err
	}
	loc, err := pgf.PosLocation(pos, pos+token.Pos(len(obj.Name())))
	if err != nil {
		return nil, err
	}
	return []protocol.Location{loc}, nil
}
