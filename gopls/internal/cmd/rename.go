// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"golang.org/x/tools/gopls/internal/protocol"
)

// transformationJSON is the JSON result of a code-transforming subcommand
// such as 'rename'.
//
// TODO: move transformationJSON, applyWorkspaceEditJSON, and buildTransformationJSON
// into a shared file once other code-transforming CLI subcommands (format, imports,
// codeaction, check -fix) add -json support.
type transformationJSON struct {
	Applied bool                      `json:"applied"`           // true if changes were written to disk (-w), false if dry-run
	Edits   map[string][]textEditJSON `json:"edits"`             // map of absolute file path to list of text edits
	Renames []fileRenameJSON          `json:"renames,omitempty"` // file renames (e.g. from package renames)
	Created []string                  `json:"created,omitempty"` // newly created file paths
	Deleted []string                  `json:"deleted,omitempty"` // deleted file paths
}

type textEditJSON struct {
	Range   rangeJSON `json:"range"`   // 1-indexed range to replace (byte columns)
	NewText string    `json:"newText"` // text to insert or replace with
}

type rangeJSON struct {
	Start point `json:"start"`
	End   point `json:"end"`
}

type fileRenameJSON struct {
	OldFile string `json:"oldFile"`
	NewFile string `json:"newFile"`
}

// rename implements the rename verb for gopls.
type rename struct {
	EditFlags
	TargetQueryFlags
	app *application

	JSON bool `flag:"json" help:"emit output in JSON format"`
}

func (r *rename) Name() string      { return "rename" }
func (r *rename) Parent() string    { return r.app.Name() }
func (r *rename) Usage() string     { return "[rename-flags] [<target>] <new-name>" }
func (r *rename) ShortHelp() string { return "rename selected identifier" }
func (r *rename) DetailedHelp(f *flag.FlagSet) {
	fmt.Fprint(f.Output(), `
Renames a symbol across the workspace.

The target may be specified by symbol name (resolved via -pkg / -pos), by a
coordinate with -pos (omitting <target>), or by a file:line:col / file:#offset
position shorthand as <target>.

By default, unified diffs of the changes are printed to stdout (same as -diff).
To specify other output formats, use -list or -json. To directly apply the
changes to the workspace, use -write.

Examples:
	$ gopls rename -w example.com/a.OldName NewName
	$ gopls rename -w -pkg example.com/a OldName NewName
	$ gopls rename -w -pos helper/helper.go:8:6 Foo
	$ gopls rename helper/helper.go:8:6 Foo
	$ gopls rename helper/helper.go:#53 Foo

rename-flags:
`)
	printFlagDefaults(f)
}

// Run renames the specified identifier and either:
// - if -json is specified, emits a JSON TransformationResult (writing to disk if -w is also set);
// - if -w is specified, updates the file(s) in place;
// - if -l is specified, prints the names of edited files; or
// - if -d is specified (or none of -w, -d, -l, -json is set), prints unified diffs of the changes.
func (r *rename) Run(ctx context.Context, args ...string) error {
	// TODO(aputman): align with the other target commands by using
	// TargetQueryFlags.parseTarget and spec.resolveLocation (removing position
	// shorthand and enforcing single-point -pos without a target symbol).
	var (
		usePos    bool
		targetArg string
		newName   string
		posSpan   span
	)
	switch len(args) {
	case 1:
		if !r.Pos.IsValid() {
			return commandLineErrorf("rename expects 2 arguments (target, new name), or 1 argument (new name) with -pos")
		}
		if r.Pkg != "" {
			return commandLineErrorf("cannot use -pkg with -pos without a target symbol")
		}
		usePos = true
		posSpan = r.Pos.span
		newName = args[0]

	case 2:
		targetArg, newName = args[0], args[1]
		if isPositionShorthand(targetArg) {
			if r.Pos.IsValid() {
				return commandLineErrorf("cannot specify both -pos and a position argument %q", targetArg)
			}
			if r.Pkg != "" {
				return commandLineErrorf("cannot use -pkg with a position argument %q", targetArg)
			}
			var err error
			posSpan, err = parseSpanErr(targetArg)
			if err != nil {
				return err
			}
			usePos = true
		}

	default:
		if r.Pos.IsValid() {
			return commandLineErrorf("rename with -pos expects 1 argument (new name) or 2 arguments (target, new name)")
		}
		return commandLineErrorf("rename expects 2 arguments (target, new name), or 1 argument (new name) with -pos")
	}

	editFlags := r.EditFlags
	if !r.JSON && !editFlags.Write && !editFlags.Diff && !editFlags.List {
		editFlags.Diff = true
	}
	r.app.editFlags = &editFlags
	cli, _, err := r.app.connect(ctx)
	if err != nil {
		return err
	}
	defer cli.terminate(ctx)

	var loc protocol.Location
	if usePos {
		file, err := cli.openFile(ctx, posSpan.URI())
		if err != nil {
			return err
		}
		loc, err = file.spanLocation(posSpan)
		if err != nil {
			return err
		}
	} else {
		root, err := os.Getwd() // resolve relative to the user's current dir
		if err != nil {
			return fmt.Errorf("finding workdir: %v", err)
		}
		target, err := resolveSingleTarget(ctx, cli, r.TargetQueryFlags, root, targetArg)
		if err != nil {
			return err
		}
		loc = target.loc
	}

	p := protocol.RenameParams{
		TextDocumentPositionParams: protocol.LocationTextDocumentPositionParams(loc),
		NewName:                    newName,
	}
	edit, err := cli.server.Rename(ctx, &p)
	if err != nil {
		return err
	}
	if r.JSON {
		return cli.applyWorkspaceEditJSON(edit, r.EditFlags)
	}
	return cli.applyWorkspaceEdit(edit)
}

// isPositionShorthand reports whether arg is a file:coords position shorthand
// rather than a symbol identifier pattern or /regexp/.
//
// TODO: move this and the -pos/position-shorthand resolution logic into
// target_query.go so other CLI subcommands can share it.
func isPositionShorthand(arg string) bool {
	if len(arg) >= 2 && strings.HasPrefix(arg, "/") && strings.HasSuffix(arg, "/") {
		return false
	}
	return strings.Contains(arg, ":")
}

// applyWorkspaceEditJSON builds a TransformationResult JSON payload for edit,
// writes changes to disk if flags.Write is set (suppressing plain-text output),
// and writes the JSON result to stdout.
func (cli *cli) applyWorkspaceEditJSON(edit *protocol.WorkspaceEdit, flags EditFlags) error {
	result, err := buildTransformationJSON(cli.client, edit, flags.Write)
	if err != nil {
		return err
	}
	if flags.Write {
		origFlags := cli.app.editFlags
		cli.app.editFlags = &EditFlags{
			Write:    true,
			Preserve: flags.Preserve,
		}
		defer func() { cli.app.editFlags = origFlags }()
		if err := cli.applyWorkspaceEdit(edit); err != nil {
			return err
		}
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "\t")
	return enc.Encode(result)
}

// buildTransformationJSON converts wsedit into a transformationJSON payload
// using 1-indexed file spans and byte columns. The applied flag records
// whether the edits were written to disk (-w).
func buildTransformationJSON(cli *client, wsedit *protocol.WorkspaceEdit, applied bool) (*transformationJSON, error) {
	res := &transformationJSON{
		Applied: applied,
		Edits:   make(map[string][]textEditJSON),
	}
	if wsedit == nil {
		return res, nil
	}
	for _, c := range wsedit.DocumentChanges {
		switch {
		case c.TextDocumentEdit != nil:
			uri := c.TextDocumentEdit.TextDocument.URI
			f := cli.getFile(uri)
			if f.err != nil {
				return nil, f.err
			}
			edits := protocol.AsTextEdits(c.TextDocumentEdit.Edits)
			if len(edits) == 0 {
				continue
			}
			filePath := uri.Path()
			for _, te := range edits {
				sp, err := f.rangeSpan(te.Range)
				if err != nil {
					return nil, err
				}
				res.Edits[filePath] = append(res.Edits[filePath], textEditJSON{
					Range: rangeJSON{
						Start: sp.Start(),
						End:   sp.End(),
					},
					NewText: te.NewText,
				})
			}
		case c.CreateFile != nil:
			res.Created = append(res.Created, c.CreateFile.URI.Path())
		case c.RenameFile != nil:
			res.Renames = append(res.Renames, fileRenameJSON{
				OldFile: c.RenameFile.OldURI.Path(),
				NewFile: c.RenameFile.NewURI.Path(),
			})
		case c.DeleteFile != nil:
			res.Deleted = append(res.Deleted, c.DeleteFile.URI.Path())
		default:
			return nil, fmt.Errorf("unknown DocumentChange: %#v", c)
		}
	}
	return res, nil
}
