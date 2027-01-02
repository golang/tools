// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mcp

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/gopls/internal/protocol"
)

func TestWriteUnifiedDiff(t *testing.T) {
	uriA := protocol.DocumentURI("file:///work/a.go")
	uriB := protocol.DocumentURI("file:///work/b.go")
	uriNew := protocol.DocumentURI("file:///work/new.go")

	docEdit := func(uri protocol.DocumentURI, edits ...protocol.TextEdit) protocol.DocumentChange {
		return protocol.DocumentChange{
			TextDocumentEdit: &protocol.TextDocumentEdit{
				TextDocument: protocol.OptionalVersionedTextDocumentIdentifier{
					TextDocumentIdentifier: protocol.TextDocumentIdentifier{URI: uri},
				},
				Edits: protocol.AsAnnotatedTextEdits(edits),
			},
		}
	}
	edit := func(sl, sc, el, ec uint32, newText string) protocol.TextEdit {
		return protocol.TextEdit{
			Range: protocol.Range{
				Start: protocol.Position{Line: sl, Character: sc},
				End:   protocol.Position{Line: el, Character: ec},
			},
			NewText: newText,
		}
	}

	tests := []struct {
		name      string
		files     map[protocol.DocumentURI]string
		changes   []protocol.DocumentChange
		want      string
		wantReads []protocol.DocumentURI // optional assertion on read order
	}{
		{
			name:  "consolidate_and_sort_edits",
			files: map[protocol.DocumentURI]string{uriA: "line1\nline2\n"},
			changes: []protocol.DocumentChange{
				// Unsorted edits within a single TextDocumentEdit, followed by another edit.
				docEdit(uriA, edit(1, 0, 1, 5, "LINE2"), edit(0, 0, 0, 5, "LINE1")),
				docEdit(uriA, edit(1, 0, 1, 5, "DONE2")),
			},
			want: "--- /work/a.go\n+++ /work/a.go\n@@ -1,2 +1,2 @@\n-line1\n-line2\n+LINE1\n+DONE2\n\n",
		},
		{
			name: "create_and_edit",
			changes: []protocol.DocumentChange{
				protocol.DocumentChangeCreate(uriNew),
				docEdit(uriNew, edit(0, 0, 0, 0, "package p\n")),
			},
			want: "--- /dev/null\n+++ /work/new.go\n@@ -0,0 +1 @@\n+package p\n\n",
		},
		{
			name:  "edit_rename_and_edit",
			files: map[protocol.DocumentURI]string{uriA: "package a\nvar x = 1\n"},
			changes: []protocol.DocumentChange{
				docEdit(uriA, edit(0, 8, 0, 9, "b")),
				protocol.DocumentChangeRename(uriA, uriB),
				docEdit(uriB, edit(1, 8, 1, 9, "2")),
			},
			want: "--- /work/a.go\n+++ /work/b.go\n@@ -1,2 +1,2 @@\n-package a\n-var x = 1\n+package b\n+var x = 2\n\n",
		},
		{
			name:  "rename_overwriting_target",
			files: map[protocol.DocumentURI]string{uriA: "a\n", uriB: "b\n"},
			changes: []protocol.DocumentChange{
				docEdit(uriB, edit(0, 0, 0, 1, "B")),
				protocol.DocumentChangeRename(uriA, uriB),
			},
			want: "--- /work/a.go\n+++ /work/b.go\n\n--- /work/b.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-b\n\n",
		},
		{
			name:  "rename_without_content_change",
			files: map[protocol.DocumentURI]string{uriA: "package a\n"},
			changes: []protocol.DocumentChange{
				protocol.DocumentChangeRename(uriA, uriB),
			},
			want: "--- /work/a.go\n+++ /work/b.go\n\n",
		},
		{
			name: "create_then_delete_noop",
			changes: []protocol.DocumentChange{
				protocol.DocumentChangeCreate(uriNew),
				docEdit(uriNew, edit(0, 0, 0, 0, "tmp\n")),
				protocol.DocumentChangeDelete(uriNew),
			},
			want: "",
		},
		{
			name:  "edit_then_delete",
			files: map[protocol.DocumentURI]string{uriA: "package a\n"},
			changes: []protocol.DocumentChange{
				docEdit(uriA, edit(0, 8, 0, 9, "b")),
				protocol.DocumentChangeDelete(uriA),
			},
			want: "--- /work/a.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-package a\n\n",
		},
		{
			name:  "net_noop_edit",
			files: map[protocol.DocumentURI]string{uriA: "a\n"},
			changes: []protocol.DocumentChange{
				docEdit(uriA, edit(0, 0, 0, 1, "b")),
				docEdit(uriA, edit(0, 0, 0, 1, "a")),
			},
			want: "",
		},
		{
			name:  "deterministic_order_and_deferred_reads",
			files: map[protocol.DocumentURI]string{uriA: "a\n", uriB: "b\n"},
			changes: []protocol.DocumentChange{
				docEdit(uriB, edit(0, 0, 0, 1, "B")),
				docEdit(uriA, edit(0, 0, 0, 1, "A")),
			},
			want:      "--- /work/a.go\n+++ /work/a.go\n@@ -1 +1 @@\n-a\n+A\n\n--- /work/b.go\n+++ /work/b.go\n@@ -1 +1 @@\n-b\n+B\n\n",
			wantReads: []protocol.DocumentURI{uriA, uriB},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got strings.Builder
			var reads []protocol.DocumentURI
			err := writeUnifiedDiffWithReader(&got, tc.changes, func(uri protocol.DocumentURI) ([]byte, error) {
				reads = append(reads, uri)
				content, ok := tc.files[uri]
				if !ok {
					return nil, fmt.Errorf("file not found: %s", uri)
				}
				return []byte(content), nil
			})
			if err != nil {
				t.Fatalf("writeUnifiedDiffWithReader failed: %v", err)
			}
			if got.String() != tc.want {
				t.Errorf("got:\n%q\nwant:\n%q", got.String(), tc.want)
			}
			if tc.wantReads != nil && !slices.Equal(reads, tc.wantReads) {
				t.Errorf("readFile order = %v, want %v", reads, tc.wantReads)
			}
		})
	}
}

func TestFormatDiagnosticRange(t *testing.T) {
	// Line 1: ASCII; Line 2: 3-byte BMP rune ('日', 1 UTF-16 unit);
	// Line 3: 4-byte non-BMP rune ('😀', 2 UTF-16 units).
	src := "package foo\nvar a = \"日\" + bad\nvar b = \"😀\" + bad\n"
	mapper := protocol.NewMapper("file:///work/a.go", []byte(src))

	rangeOf := func(line, substr string) protocol.Range {
		t.Helper()
		idx := strings.Index(src, line)
		sub := strings.Index(line, substr)
		rng, err := mapper.OffsetRange(idx+sub, idx+sub+len(substr))
		if err != nil {
			t.Fatalf("OffsetRange: %v", err)
		}
		return rng
	}

	for _, tc := range []struct {
		name   string
		mapper *protocol.Mapper
		rng    protocol.Range
		want   string
	}{
		{"ascii", mapper, rangeOf("package foo", "foo"), "1:9-1:12"},
		{"multibyte_bmp", mapper, rangeOf(`var a = "日" + bad`, "bad"), "2:17-2:20"},
		{"non_bmp_surrogate_pair", mapper, rangeOf(`var b = "😀" + bad`, "bad"), "3:18-3:21"},
		{"nil_mapper_fallback", nil, protocol.Range{
			Start: protocol.Position{Line: 1, Character: 4},
			End:   protocol.Position{Line: 1, Character: 7},
		}, "2:5-2:8"},
		{"out_of_bounds_fallback", mapper, protocol.Range{
			Start: protocol.Position{Line: 99, Character: 2},
			End:   protocol.Position{Line: 99, Character: 5},
		}, "100:3-100:6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatDiagnosticRange(tc.mapper, tc.rng); got != tc.want {
				t.Errorf("formatDiagnosticRange(%v) = %q, want %q", tc.rng, got, tc.want)
			}
		})
	}
}
