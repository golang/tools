// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mcp

// This file defines the "diagnostics" operation, which is responsible for
// returning diagnostics for the input file.

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/gopls/internal/cache"
	"golang.org/x/tools/gopls/internal/golang"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/internal/diff"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type diagnosticsParams struct {
	File string `json:"file" jsonschema:"the absolute path to the file to diagnose"`
}

func (h *handler) fileDiagnosticsHandler(ctx context.Context, req *mcp.CallToolRequest, params diagnosticsParams) (*mcp.CallToolResult, any, error) {
	countGoFileDiagnosticsMCP.Inc()
	fh, snapshot, release, err := h.fileOf(ctx, params.File)
	if err != nil {
		return nil, nil, err
	}
	defer release()

	diagnostics, fixes, err := h.diagnoseFile(ctx, snapshot, fh.URI())
	if err != nil {
		return nil, nil, err
	}

	var builder strings.Builder
	if len(diagnostics) == 0 {
		return textResult("No diagnostics"), nil, nil
	}

	if err := summarizeDiagnostics(ctx, snapshot, &builder, diagnostics, fixes); err != nil {
		return nil, nil, err
	}

	return textResult(builder.String()), nil, nil
}

// diagnoseFile diagnoses a single file, including go/analysis and quick fixes.
func (h *handler) diagnoseFile(ctx context.Context, snapshot *cache.Snapshot, uri protocol.DocumentURI) ([]*cache.Diagnostic, map[*cache.Diagnostic]*protocol.CodeAction, error) {
	diagnostics, err := golang.DiagnoseFile(ctx, snapshot, uri)
	if err != nil {
		return nil, nil, err
	}
	if len(diagnostics) == 0 {
		return nil, nil, nil
	}

	// LSP [protocol.Diagnostic]s do not carry code edits directly.
	// Instead, gopls provides associated [protocol.CodeAction]s with their
	// diagnostics field populated.
	// Ignore errors. It is still valuable to provide only the diagnostic
	// without any text edits.
	// TODO(hxjiang): support code actions that returns call back command.
	actions, _ := h.lspServer.CodeAction(ctx, &protocol.CodeActionParams{
		TextDocument: protocol.TextDocumentIdentifier{
			URI: uri,
		},
		Context: protocol.CodeActionContext{
			Only:        []protocol.CodeActionKind{protocol.QuickFix},
			Diagnostics: cache.ToProtocolDiagnostics(diagnostics...),
		},
	})

	type key struct {
		Message string
		Range   protocol.Range
	}

	actionMap := make(map[key]*protocol.CodeAction)
	for _, action := range actions {
		for _, d := range action.Diagnostics {
			k := key{d.MessageString(), d.Range}
			if alt, ok := actionMap[k]; !ok || !alt.IsPreferred && action.IsPreferred {
				actionMap[k] = &action
			}
		}
	}

	fixes := make(map[*cache.Diagnostic]*protocol.CodeAction)
	for _, d := range diagnostics {
		if fix, ok := actionMap[key{d.Message, d.Range}]; ok {
			fixes[d] = fix
		}
	}
	return diagnostics, fixes, nil
}

func summarizeDiagnostics(ctx context.Context, snapshot *cache.Snapshot, w *strings.Builder, diagnostics []*cache.Diagnostic, fixes map[*cache.Diagnostic]*protocol.CodeAction) error {
	var (
		mapperURI protocol.DocumentURI
		mapper    *protocol.Mapper
	)
	for _, d := range diagnostics {
		if d.URI != mapperURI {
			mapperURI = d.URI
			mapper = nil
			if d.URI != "" {
				fh, err := snapshot.ReadFile(ctx, d.URI)
				if err != nil {
					return err
				}
				if content, err := fh.Content(); err == nil {
					mapper = protocol.NewMapper(d.URI, content)
				}
			}
		}
		fmt.Fprintf(w, "%s: [%s] %s\n", formatDiagnosticRange(mapper, d.Range), d.Severity, d.Message)

		fix, ok := fixes[d]
		if ok && fix.Edit != nil {
			w.WriteString("Fix:\n")
			if err := writeUnifiedDiff(ctx, snapshot, w, fix.Edit.DocumentChanges); err != nil {
				return err
			}
			w.WriteString("\n")
		}
	}
	return nil
}

// formatDiagnosticRange formats r as 1-based line and UTF-8 byte column
// numbers (matching go and gopls CLI), falling back to 1-based UTF-16
// code-unit columns if mapper is nil or r cannot be mapped.
func formatDiagnosticRange(mapper *protocol.Mapper, r protocol.Range) string {
	if mapper != nil {
		if startOff, endOff, err := mapper.RangeOffsets(r); err == nil {
			startLine, startCol := mapper.OffsetLineCol8(startOff)
			endLine, endCol := mapper.OffsetLineCol8(endOff)
			return fmt.Sprintf("%d:%d-%d:%d", startLine, startCol, endLine, endCol)
		}
	}
	return fmt.Sprintf("%d:%d-%d:%d", r.Start.Line+1, r.Start.Character+1, r.End.Line+1, r.End.Character+1)
}

// writeUnifiedDiff consolidates changes targeting the same file and writes
// unified diffs to w in deterministic file order.
//
// All returned diffs use forward slash ('/') as the file path separator for
// consistency, regardless of the original system's separator.
func writeUnifiedDiff(ctx context.Context, snapshot *cache.Snapshot, w *strings.Builder, changes []protocol.DocumentChange) error {
	return writeUnifiedDiffWithReader(w, changes, func(uri protocol.DocumentURI) ([]byte, error) {
		fh, err := snapshot.ReadFile(ctx, uri)
		if err != nil {
			return nil, err
		}
		return fh.Content()
	})
}

func writeUnifiedDiffWithReader(w *strings.Builder, changes []protocol.DocumentChange, readFile func(protocol.DocumentURI) ([]byte, error)) error {
	type fileDiff struct {
		oldURI protocol.DocumentURI // empty if created
		newURI protocol.DocumentURI // empty if deleted
		edits  []*protocol.TextDocumentEdit
	}

	var files []*fileDiff
	byURI := make(map[protocol.DocumentURI]*fileDiff)

	existing := func(uri protocol.DocumentURI) *fileDiff {
		if f, ok := byURI[uri]; ok {
			return f
		}
		f := &fileDiff{oldURI: uri, newURI: uri}
		files = append(files, f)
		byURI[uri] = f
		return f
	}

	// Pass 1: consolidate per-file operations without holding file contents.
	for _, change := range changes {
		switch {
		case change.CreateFile != nil:
			uri := change.CreateFile.URI
			if prev, ok := byURI[uri]; ok {
				prev.newURI = ""
				prev.edits = nil
			}
			f := &fileDiff{newURI: uri}
			files = append(files, f)
			byURI[uri] = f

		case change.DeleteFile != nil:
			uri := change.DeleteFile.URI
			f := existing(uri)
			f.newURI = ""
			f.edits = nil
			delete(byURI, uri)

		case change.RenameFile != nil:
			oldURI, newURI := change.RenameFile.OldURI, change.RenameFile.NewURI
			f := existing(oldURI)
			delete(byURI, oldURI)
			if prev, ok := byURI[newURI]; ok {
				prev.newURI = ""
				prev.edits = nil
			}
			f.newURI = newURI
			byURI[newURI] = f

		case change.TextDocumentEdit != nil:
			uri := change.TextDocumentEdit.TextDocument.URI
			f := existing(uri)
			f.edits = append(f.edits, change.TextDocumentEdit)
		}
	}

	diffPath := func(uri protocol.DocumentURI) string {
		if uri == "" {
			return "/dev/null"
		}
		return filepath.ToSlash(uri.Path())
	}
	sortKey := func(f *fileDiff) string {
		if f.oldURI != "" {
			return diffPath(f.oldURI)
		}
		return diffPath(f.newURI)
	}
	slices.SortStableFunc(files, func(a, b *fileDiff) int {
		return cmp.Compare(sortKey(a), sortKey(b))
	})

	// Pass 2: read, apply edits, and diff one file at a time.
	for _, f := range files {
		if f.oldURI == "" && f.newURI == "" {
			continue // created and deleted within the same change set
		}
		var oldContent, curContent []byte
		if f.oldURI != "" {
			var err error
			oldContent, err = readFile(f.oldURI)
			if err != nil {
				return err
			}
		}
		if f.newURI != "" {
			curContent = oldContent
			for _, edit := range f.edits {
				mapper := protocol.NewMapper(edit.TextDocument.URI, curContent)
				var err error
				curContent, _, err = protocol.ApplyEdits(mapper, protocol.AsTextEdits(edit.Edits))
				if err != nil {
					return err
				}
			}
		}
		oldPath, newPath := diffPath(f.oldURI), diffPath(f.newURI)
		if u := diff.Unified(oldPath, newPath, string(oldContent), string(curContent)); u != "" {
			w.WriteString(u)
			w.WriteString("\n")
		} else if oldPath != newPath {
			// File created empty, deleted empty, or renamed without content edits.
			fmt.Fprintf(w, "--- %s\n+++ %s\n\n", oldPath, newPath)
		}
	}
	return nil
}
