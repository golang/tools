// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package govet

import (
	"context"
	"errors"
	"go/token"
	"go/types"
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
	decl, _, err := enclosingVar(pv.File, pv.Mapper, rng)
	if err != nil || decl == nil {
		return nil, err
	}
	pkg, obj, err := lookupVar(ctx, snapshot, metadata.PackagePath(decl.Var.PkgPath), decl.Var.Name)
	if err != nil || obj == nil {
		return nil, err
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

// lookupVar resolves (pkgPath, name) to its declaring package and Go object,
// or (nil, nil, nil) if pkgPath cannot be loaded or name is unresolved.
//
// A package that no Go file imports is loaded on demand; see
// [cache.Snapshot.NarrowestMetadataForPath].
func lookupVar(ctx context.Context, snapshot *cache.Snapshot, pkgPath metadata.PackagePath, name string) (*cache.Package, types.Object, error) {
	mp, err := snapshot.NarrowestMetadataForPath(ctx, pkgPath)
	if err != nil {
		if errors.Is(err, cache.ErrNoPackageMetadata) {
			// The package could not be loaded offline (e.g., a misspelled
			// path, or a module that is not required in go.mod or not yet
			// downloaded). Treat it as unresolved for now.
			// TODO(golang/go#82464): consider returning err once go.vet
			// files are enabled by default.
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if mp.ForTest != "" || mp.Name == "main" { // test-only or non-importable package
		return nil, nil, nil
	}

	pkgs, err := snapshot.TypeCheck(ctx, mp.ID)
	if err != nil {
		return nil, nil, err
	}
	pkg := pkgs[0]
	obj := pkg.Types().Scope().Lookup(name)
	if obj == nil || !obj.Pos().IsValid() { // unresolved or predeclared (e.g. unsafe.Sizeof)
		return nil, nil, nil
	}
	return pkg, obj, nil
}

// enclosingVar returns the declaration whose qualified pkg.Var token encloses
// rng in f, along with the range of that token, or (nil, protocol.Range{}, nil)
// if rng does not lie within a qualified pkg.Var token.
func enclosingVar(f *vetfile.File, mapper *protocol.Mapper, rng protocol.Range) (*vetfile.Decl, protocol.Range, error) {
	startOffset, endOffset, err := mapper.RangeOffsets(rng)
	if err != nil {
		return nil, protocol.Range{}, err
	}

	// Decls are in strictly ascending, non-overlapping byte order.
	i, ok := slices.BinarySearchFunc(f.Decls, startOffset, func(d *vetfile.Decl, offset int) int {
		if d.Syntax.End.Byte < offset {
			return -1
		}
		if d.Syntax.Start.Byte > offset {
			return +1
		}
		return 0
	})
	if !ok { // no enclosing declaration
		return nil, protocol.Range{}, nil
	}
	enclosing := f.Decls[i]
	if enclosing.Name != "" { // disable by analyzer name (no Go symbol)
		return nil, protocol.Range{}, nil
	}
	scopeIdx := 1
	if enclosing.Syntax.InBlock {
		scopeIdx = 0
	}
	refIdx := scopeIdx + 1
	refStart, refEnd, err := tokenSpan(mapper.Content, enclosing.Syntax, refIdx, refIdx+1)
	if err != nil {
		return nil, protocol.Range{}, err
	}
	// Only the qualified pkg.Var token has a static Go declaration;
	// suite member names (e.g. pkg.Suite[a, b]) are Analyzer.Name values
	// determined at runtime and cannot be reliably located statically.
	if !(refStart <= startOffset && endOffset <= refEnd) {
		return nil, protocol.Range{}, nil
	}
	refRange, err := mapper.OffsetRange(refStart, refEnd)
	if err != nil {
		return nil, protocol.Range{}, err
	}
	return enclosing, refRange, nil
}
