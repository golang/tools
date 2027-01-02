// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"context"
	"flag"
	"fmt"

	"golang.org/x/tools/gopls/internal/protocol"
)

// imports implements the import verb for gopls.
type imports struct {
	EditFlags
	app *application
}

func (t *imports) Name() string      { return "imports" }
func (t *imports) Parent() string    { return t.app.Name() }
func (t *imports) Usage() string     { return "[imports-flags] <filename>..." }
func (t *imports) ShortHelp() string { return "updates import statements" }
func (t *imports) DetailedHelp(f *flag.FlagSet) {
	fmt.Fprintf(f.Output(), `
Example: update imports statements in a file:

	$ gopls imports -w internal/cmd/check.go

imports-flags:
`)
	printFlagDefaults(f)
}

// Run organizes imports in the specified files and either:
// - if -w is specified, updates the files in place;
// - if -d is specified, prints out unified diffs of the changes;
// - if -l is specified, prints the names of edited files; or
// - otherwise, prints the new versions to stdout.
func (t *imports) Run(ctx context.Context, args ...string) error {
	if len(args) == 0 {
		return nil
	}
	t.app.editFlags = &t.EditFlags
	cli, _, err := t.app.connect(ctx)
	if err != nil {
		return err
	}
	defer cli.terminate(ctx)

	for _, arg := range args {
		from := parseSpan(arg)
		uri := from.URI()
		file, err := cli.openFile(ctx, uri)
		if err != nil {
			return err
		}
		actions, err := cli.server.CodeAction(ctx, &protocol.CodeActionParams{
			TextDocument: protocol.TextDocumentIdentifier{
				URI: uri,
			},
			Context: protocol.CodeActionContext{
				Only: []protocol.CodeActionKind{protocol.SourceOrganizeImports},
			},
		})
		if err != nil {
			return fmt.Errorf("%v: %v", from, err)
		}
		var edits []protocol.TextEdit
		for _, a := range actions {
			for _, c := range a.Edit.DocumentChanges {
				// This code action should affect only the specified file;
				// it is safe to ignore others.
				if c.TextDocumentEdit != nil && c.TextDocumentEdit.TextDocument.URI == uri {
					edits = append(edits, protocol.AsTextEdits(c.TextDocumentEdit.Edits)...)
				}
			}
		}
		if err := applyTextEdits(file.mapper, edits, t.app.editFlags); err != nil {
			return err
		}
	}
	return nil
}
