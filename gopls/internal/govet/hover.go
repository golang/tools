// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package govet

import (
	"context"

	"golang.org/x/tools/gopls/internal/cache"
	"golang.org/x/tools/gopls/internal/cache/metadata"
	"golang.org/x/tools/gopls/internal/file"
	"golang.org/x/tools/gopls/internal/golang"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/internal/event"
)

// Hover handles the textDocument/hover request for go.vet files.
// If pkgURL is non-nil, it is used to generate doc links.
func Hover(ctx context.Context, snapshot *cache.Snapshot, pkgURL golang.PkgURLFunc, fh file.Handle, rng protocol.Range) (*protocol.Hover, error) {
	ctx, done := event.Start(ctx, "govet.Hover")
	defer done()

	pv, err := snapshot.ParseVet(ctx, fh)
	if err != nil {
		return nil, err
	}
	decl, refRange, err := enclosingVar(pv.File, pv.Mapper, rng)
	if err != nil || decl == nil {
		return nil, err
	}
	pkg, obj, err := lookupVar(ctx, snapshot, metadata.PackagePath(decl.Var.PkgPath), decl.Var.Name)
	if err != nil || obj == nil {
		return nil, err
	}

	contents, err := golang.HoverObject(ctx, snapshot, pkgURL, pkg, obj)
	if err != nil || contents == nil {
		return nil, err
	}
	return &protocol.Hover{
		Contents: *contents,
		Range:    refRange,
	}, nil
}
