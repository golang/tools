// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package govet implements language-server features for go.vet files.
package govet

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/gopls/internal/cache"
	"golang.org/x/tools/gopls/internal/cache/metadata"
	"golang.org/x/tools/gopls/internal/file"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/util/pathutil"
	"golang.org/x/tools/gopls/internal/util/vetfile"
	"golang.org/x/tools/internal/collection/set"
	"golang.org/x/tools/internal/event"
)

// Diagnostics returns diagnostics for go.vet files relevant to workspacePkgs
// as well as any open go.vet overlays.
func Diagnostics(ctx context.Context, snapshot *cache.Snapshot, workspacePkgs []*metadata.Package) (map[protocol.DocumentURI][]*cache.Diagnostic, error) {
	ctx, done := event.Start(ctx, "govet.Diagnostics", snapshot.Labels()...)
	defer done()

	// Collect candidate directories that may contain go.vet files relevant to
	// workspace packages (package dirs and their ancestors up to the module
	// root or GOROOT/src).
	dirs := make(set.Set[string])

	var gorootSrc string
	if goroot := snapshot.View().Folder().Env.GOROOT; goroot != "" {
		gorootSrc = filepath.Join(goroot, "src")
	}
	for _, mp := range workspacePkgs {
		var dir string
		switch {
		case len(mp.GoFiles) > 0:
			dir = mp.GoFiles[0].DirPath()
		case len(mp.CompiledGoFiles) > 0:
			dir = mp.CompiledGoFiles[0].DirPath()
		default:
			continue
		}
		pkgPath := mp.PkgPath
		if mp.ForTest != "" {
			pkgPath = mp.ForTest
		}
		var modPath string
		if mp.Module != nil {
			modPath = mp.Module.Path
		}
		inGOROOT := mp.Module == nil && gorootSrc != "" && pathutil.InDir(gorootSrc, dir)
		for dir := range vetfile.Dirs(dir, string(pkgPath), modPath, inGOROOT, gorootSrc) {
			dirs.Insert(dir)
		}
	}

	files := make(map[protocol.DocumentURI]file.Handle)
	for dir := range dirs {
		uri := protocol.URIFromPath(filepath.Join(dir, vetfile.Name))
		fh, err := snapshot.ReadFile(ctx, uri)
		if err != nil {
			return nil, err
		}
		if _, err := fh.Content(); err != nil {
			continue // no go.vet in this directory
		}
		files[uri] = fh
	}

	// Also include any open go.vet overlays.
	for _, fh := range snapshot.Overlays() {
		if snapshot.FileKind(fh) == file.Vet {
			files[fh.URI()] = fh
		}
	}

	reports := make(map[protocol.DocumentURI][]*cache.Diagnostic, len(files))
	for uri, fh := range files {
		isGOROOTSrc := gorootSrc != "" && uri.DirPath() == gorootSrc
		diags, err := diagnoseOne(ctx, snapshot, fh, isGOROOTSrc)
		if err != nil {
			return nil, err
		}
		reports[uri] = diags
	}
	return reports, nil
}

func diagnoseOne(ctx context.Context, snapshot *cache.Snapshot, fh file.Handle, allowGlobal bool) ([]*cache.Diagnostic, error) {
	pv, err := snapshot.ParseVet(ctx, fh)
	if err != nil {
		return nil, err
	}
	if len(pv.ParseErrors) > 0 {
		return pv.ParseErrors, nil
	}

	if allowGlobal {
		return nil, nil
	}

	var diags []*cache.Diagnostic
	for _, d := range pv.File.Decls {
		if d.Scope == "global" {
			scopeIdx := 1
			if d.Syntax.InBlock {
				scopeIdx = 0
			}
			start, end, err := tokenSpan(pv.Mapper.Content, d.Syntax, scopeIdx, scopeIdx+1)
			if err != nil {
				return nil, err
			}
			rng, err := pv.Mapper.OffsetRange(start, end)
			if err != nil {
				return nil, err
			}
			diags = append(diags, &cache.Diagnostic{
				URI:      fh.URI(),
				Range:    rng,
				Severity: protocol.SeverityError,
				Source:   cache.VetFileError,
				Message:  "enable global: the global scope is permitted only in GOROOT/src/go.vet",
			})
		}
	}
	return diags, nil
}

// tokenSpan returns the [start, end) byte offsets within content of tokens
// [startTok, endTok) in line.
// Precondition: 0 <= startTok < endTok <= len(line.Token).
func tokenSpan(content []byte, line *modfile.Line, startTok, endTok int) (start, end int, err error) {
	if !(0 <= startTok && startTok < endTok && endTok <= len(line.Token)) {
		panic(fmt.Sprintf("tokenSpan: invalid range [%d:%d] (%d tokens)", startTok, endTok, len(line.Token)))
	}
	// TODO: make the eventual vetfile.ParseFile API record token
	// positions accurately so we don't need to use tricks like this.
	offset, lineEnd := line.Start.Byte, line.End.Byte
	for i, tok := range line.Token[:endTok] {
		rest := content[offset:lineEnd]
		trimmed := bytes.TrimLeft(rest, " \t\r")
		offset += len(rest) - len(trimmed)
		if !bytes.HasPrefix(trimmed, []byte(tok)) {
			return 0, 0, fmt.Errorf("token %q not found in line", tok)
		}
		if i == startTok {
			start = offset
		}
		offset += len(tok)
	}
	return start, offset, nil
}
