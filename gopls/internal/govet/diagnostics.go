// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package govet implements language-server features for go.vet files.
package govet

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"path/filepath"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/gopls/internal/cache"
	"golang.org/x/tools/gopls/internal/cache/metadata"
	"golang.org/x/tools/gopls/internal/file"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/util/vetfile"
	"golang.org/x/tools/internal/event"
)

// Diagnostics returns diagnostics for go.vet files relevant to workspacePkgs
// as well as any open go.vet overlays.
func Diagnostics(ctx context.Context, snapshot *cache.Snapshot, workspacePkgs []*metadata.Package) (map[protocol.DocumentURI][]*cache.Diagnostic, error) {
	ctx, done := event.Start(ctx, "govet.Diagnostics", snapshot.Labels()...)
	defer done()

	// Collect candidate directories that may contain go.vet files relevant to
	// workspace packages (package dirs and their ancestors up to the module
	// root or GOROOT/src), along with each directory's import path.
	dirPaths := make(map[string]string)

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
		maps.Insert(dirPaths, vetfile.EnclosingDirs(dir, string(pkgPath), modPath, gorootSrc))
	}

	files := make(map[protocol.DocumentURI]file.Handle)
	for dir := range dirPaths {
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
	// TODO(hxjiang): some open go.vet overlays belong to the workspace even
	// without .go files beneath them; populate dirPaths for them as well.
	for _, fh := range snapshot.Overlays() {
		if snapshot.FileKind(fh) == file.Vet {
			files[fh.URI()] = fh
		}
	}

	if len(files) == 0 {
		return nil, nil
	}

	meta, err := snapshot.LoadMetadataGraph(ctx)
	if err != nil {
		return nil, err
	}

	reports := make(map[protocol.DocumentURI][]*cache.Diagnostic, len(files))
	for uri, fh := range files {
		dir := uri.DirPath()
		dirPath, inWorkspace := dirPaths[dir]
		fromStd := vetfile.InStd(dir, dirPath, gorootSrc)
		isGOROOTSrc := gorootSrc != "" && dir == gorootSrc
		diags, err := diagnoseOne(ctx, snapshot, meta, fh, dirPath, inWorkspace, fromStd, isGOROOTSrc)
		if err != nil {
			return nil, err
		}
		reports[uri] = diags
	}
	return reports, nil
}

func diagnoseOne(ctx context.Context, snapshot *cache.Snapshot, meta *metadata.Graph, fh file.Handle, dirPath string, inWorkspace, fromStd, allowGlobal bool) ([]*cache.Diagnostic, error) {
	pv, err := snapshot.ParseVet(ctx, fh)
	if err != nil {
		if pv == nil || len(pv.ParseErrors) == 0 {
			return nil, err
		}
		return pv.ParseErrors, nil
	}

	var diags []*cache.Diagnostic
	addDiag := func(start, end int, msg string) error {
		rng, err := pv.Mapper.OffsetRange(start, end)
		if err != nil {
			return err
		}
		diags = append(diags, &cache.Diagnostic{
			URI:      fh.URI(),
			Range:    rng,
			Severity: protocol.SeverityError,
			Source:   cache.VetFileError,
			Message:  msg,
		})
		return nil
	}
	for _, d := range pv.File.Decls {
		scopeIdx := 1
		if d.Syntax.InBlock {
			scopeIdx = 0
		}
		if d.Scope == "global" && !allowGlobal {
			start, end, err := tokenSpan(pv.Mapper.Content, d.Syntax, scopeIdx, scopeIdx+1)
			if err != nil {
				return nil, err
			}
			if err := addDiag(start, end, "enable global: the global scope is permitted only in GOROOT/src/go.vet"); err != nil {
				return nil, err
			}
		}
		if !inWorkspace {
			continue // no known dirPath; skip workspace-dependent checks
		}
		if d.Name != "" {
			continue // disable by analyzer name (resolved at runtime, no Go symbol)
		}
		refIdx := scopeIdx + 1
		if !vetfile.Visible(dirPath, fromStd, d.Var.PkgPath) {
			start, _, err := tokenSpan(pv.Mapper.Content, d.Syntax, refIdx, refIdx+1)
			if err != nil {
				return nil, err
			}
			if err := addDiag(start, start+len(d.Var.PkgPath), fmt.Sprintf("%s %s: use of internal package %s not allowed", d.Verb(), d.Ref(), d.Var.PkgPath)); err != nil {
				return nil, err
			}
			continue
		}
		// Query the already-loaded metadata graph directly rather than
		// snapshot.NarrowestMetadataForPath so typing in go.vet does not
		// invoke go list on every keystroke.
		mp := meta.NarrowestForPath(metadata.PackagePath(d.Var.PkgPath))
		if mp == nil {
			// The package is not loaded: it may not exist, or it may be an
			// analyzer package that no Go file imports.
			// TODO(hxjiang): report a diagnostic when the referenced
			// package cannot be found once go.vet files are enabled by
			// default (no longer behind GOEXPERIMENT=vetfiles). That needs
			// a way to tell the two cases apart without loading here.
			continue
		}
		if mp.ForTest != "" {
			continue // test-only package; skip silently
		}
		if mp.Name == "main" {
			start, _, err := tokenSpan(pv.Mapper.Content, d.Syntax, refIdx, refIdx+1)
			if err != nil {
				return nil, err
			}
			if err := addDiag(start, start+len(d.Var.PkgPath), fmt.Sprintf("%s %s: package %s is a program, not an importable package", d.Verb(), d.Ref(), d.Var.PkgPath)); err != nil {
				return nil, err
			}
			continue
		}
		// TODO(hxjiang): check that the referenced variable exists in the
		// package and has the expected analyzer or suite type.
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
