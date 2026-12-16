// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package goasm

import (
	"context"

	"golang.org/x/tools/gopls/internal/cache"
	"golang.org/x/tools/gopls/internal/file"
	"golang.org/x/tools/gopls/internal/golang"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/internal/event"
)

// Hover handles the textDocument/hover request for Go assembly files.
// If pkgURL is non-nil, it is used to generate doc links.
func Hover(ctx context.Context, snapshot *cache.Snapshot, pkgURL golang.PkgURLFunc, fh file.Handle, rng protocol.Range) (*protocol.Hover, error) {
	ctx, done := event.Start(ctx, "goasm.Hover")
	defer done()

	res, err := resolve(ctx, snapshot, fh, rng)
	if err != nil {
		return nil, err
	}
	if res.obj == nil {
		// The cursor is not on an identifier, or the symbol has no Go
		// declaration (a label or asm-only TEXT/GLOBL): there is no
		// non-obvious information to report.
		return nil, nil
	}

	identRange, err := res.file.IdentRange(*res.found)
	if err != nil {
		return nil, err
	}

	contents, err := golang.HoverObject(ctx, snapshot, pkgURL, res.pkg, res.obj)
	if err != nil || contents == nil {
		return nil, err
	}
	return &protocol.Hover{
		Contents: *contents,
		Range:    identRange,
	}, nil
}
