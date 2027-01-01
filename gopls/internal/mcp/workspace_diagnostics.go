// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mcp

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/tools/gopls/internal/cache"
	"golang.org/x/tools/gopls/internal/protocol"
)

type workspaceDiagnosticsParams struct {
	Files []string `json:"files,omitempty" jsonschema:"absolute paths to active files, if any"`
}

func (h *handler) workspaceDiagnosticsHandler(ctx context.Context, req *mcp.CallToolRequest, params workspaceDiagnosticsParams) (*mcp.CallToolResult, any, error) {
	countGoDiagnosticsMCP.Inc()

	// Group the files by view, in order of first occurrence. Without files,
	// diagnose the default view.
	//
	// Don't hold a snapshot while calling fileOf, which may wait for a view to
	// load: that could deadlock with shutdown, which waits for snapshots.
	var views []*cache.View
	files := make(map[*cache.View][]protocol.DocumentURI)
	if len(params.Files) == 0 {
		snapshot, release, err := h.snapshot(ctx)
		if err != nil {
			return nil, nil, err
		}
		views = append(views, snapshot.View())
		release()
	}
	// Load all projects first, as they may affect the choice of view.
	for _, file := range params.Files {
		if _, err := h.selectProject(ctx, protocol.URIFromPath(file).DirPath()); err != nil {
			return nil, nil, err
		}
	}
	for _, file := range params.Files {
		fh, snapshot, release, err := h.fileOf(ctx, file)
		if err != nil {
			return nil, nil, err
		}
		view := snapshot.View()
		release()
		if !slices.Contains(views, view) {
			views = append(views, view)
		}
		files[view] = append(files[view], fh.URI())
	}

	var b strings.Builder
	for _, view := range views {
		snapshot, release, err := view.Snapshot()
		if err != nil {
			// The view was shut down. Use its replacement.
			if uris := files[view]; len(uris) > 0 {
				snapshot, release, err = h.session.SnapshotOf(ctx, uris[0])
			} else {
				snapshot, release, err = h.snapshot(ctx)
			}
			if err != nil {
				return nil, nil, err
			}
		}
		// This may not be the snapshot for which the packages were loaded above.
		if err := h.loadNewPackages(ctx, snapshot); err != nil {
			release()
			return nil, nil, err
		}
		err = h.writeDiagnostics(ctx, &b, snapshot, files[view])
		release()
		if err != nil {
			return nil, nil, err
		}
	}
	if b.Len() == 0 {
		return textResult("No diagnostics."), nil, nil
	}

	return textResult(b.String()), nil, nil
}

// writeDiagnostics writes a summary of the diagnostics for all workspace
// packages of the snapshot, with additional diagnostics for the given files.
func (h *handler) writeDiagnostics(ctx context.Context, b *strings.Builder, snapshot *cache.Snapshot, files []protocol.DocumentURI) error {
	pkgs, err := snapshot.WorkspaceMetadata(ctx) // awaits reloading, unlike WorkspacePackages
	if err != nil {
		return err
	}
	ids := make([]cache.PackageID, len(pkgs))
	for i, pkg := range pkgs {
		ids[i] = pkg.ID
	}
	diagnostics, err := snapshot.PackageDiagnostics(ctx, ids...)
	if err != nil {
		return fmt.Errorf("diagnostics failed: %v", err)
	}

	fixes := make(map[*cache.Diagnostic]*protocol.CodeAction)
	for _, uri := range files {
		// Get more specific diagnostics for the file in question.
		fileDiagnostics, fileFixes, err := h.diagnoseFile(ctx, snapshot, uri)
		if err != nil {
			return fmt.Errorf("diagnostics failed: %v", err)
		}
		diagnostics[uri] = fileDiagnostics
		maps.Copy(fixes, fileFixes)
	}

	for _, uri := range slices.Sorted(maps.Keys(diagnostics)) {
		if diags := diagnostics[uri]; len(diags) > 0 {
			fmt.Fprintf(b, "File `%s` has the following diagnostics:\n", uri.Path())
			if err := summarizeDiagnostics(ctx, snapshot, b, diags, fixes); err != nil {
				return err
			}
			fmt.Fprintln(b)
		}
	}
	return nil
}
