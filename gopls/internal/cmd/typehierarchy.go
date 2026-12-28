// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"

	"golang.org/x/tools/gopls/internal/protocol"
)

// typeHierarchyJSON is the result of a 'super-types' or 'sub-types' query.
type typeHierarchyJSON struct {
	Types []typeHierarchyItemJSON `json:"types"`
	Total int                     `json:"total"` // number of related types found, before applying -limit
}

type typeHierarchyItemJSON struct {
	Name     string `json:"name"`     // Qualified name of the related type
	Kind     string `json:"kind"`     // "interface" | "concrete"
	Relation string `json:"relation"` // "implements" | "implemented-by"
	Location span   `json:"location"`
	Context  string `json:"context,omitempty"` // Surrounding code context (present if -context > 0)
}

// TypeHierarchyFlags defines flags shared by super-types and sub-types.
// The type is exported for flag reflection.
type TypeHierarchyFlags struct {
	TargetQueryFlags
	app *application

	Context int  `flag:"context" help:"number of lines of surrounding code context to print around each result (inclusive of the result's line, so 1 prints just the matching line)"`
	Limit   int  `flag:"limit" help:"maximum number of results to return (0 means no limit)"`
	JSON    bool `flag:"json" help:"emit output in JSON format"`
}

type typeHierarchyDirection uint8

const (
	typeHierarchySuper typeHierarchyDirection = iota
	typeHierarchySub
)

// superTypes implements the super-types verb for gopls.
type superTypes struct {
	TypeHierarchyFlags
}

func (t *superTypes) Name() string      { return "super-types" }
func (t *superTypes) Parent() string    { return t.app.Name() }
func (t *superTypes) Usage() string     { return "[super-types-flags] [<target>]" }
func (t *superTypes) ShortHelp() string { return "display supertypes of a type" }
func (t *superTypes) DetailedHelp(f *flag.FlagSet) {
	fmt.Fprint(f.Output(), `
Lists the supertypes (non-empty interfaces satisfied by the target) of a
named type.

Each result includes its location, relation ("implements"), qualified type
name, and kind ("interface"). If there are no results, "no supertypes found"
is printed instead (with -json, the list of types is empty). If -limit
truncates the results, a final line reports how many were shown out of the
total (with -json, see the "total" field).

The target may be specified by symbol name (resolved via -pkg / -pos) or
by a file position with -pos (omitting <target>).

Examples:
	$ gopls super-types io.ReadCloser
	$ gopls super-types -pkg example.com/a T
	$ gopls super-types -pos helper/helper.go:8:6
	$ gopls super-types -context=1 io.ReadCloser

super-types-flags:
`)
	printFlagDefaults(f)
}

func (t *superTypes) Run(ctx context.Context, args ...string) error {
	return t.runTypeHierarchy(ctx, t.Name(), typeHierarchySuper, args)
}

// subTypes implements the sub-types verb for gopls.
type subTypes struct {
	TypeHierarchyFlags
}

func (t *subTypes) Name() string      { return "sub-types" }
func (t *subTypes) Parent() string    { return t.app.Name() }
func (t *subTypes) Usage() string     { return "[sub-types-flags] [<target>]" }
func (t *subTypes) ShortHelp() string { return "display subtypes of a type" }
func (t *subTypes) DetailedHelp(f *flag.FlagSet) {
	fmt.Fprint(f.Output(), `
Lists the subtypes (types satisfying the target interface) of a named type.

Each result includes its location, relation ("implemented-by"), qualified
type name, and kind ("interface" or "concrete"). If there are no results,
"no subtypes found" is printed instead (with -json, the list of types is
empty). If -limit truncates the results, a final line reports how many were
shown out of the total (with -json, see the "total" field).

The target may be specified by symbol name (resolved via -pkg / -pos) or
by a file position with -pos (omitting <target>).

Examples:
	$ gopls sub-types io.Writer
	$ gopls sub-types -pkg example.com/a I
	$ gopls sub-types -pos helper/helper.go:8:6
	$ gopls sub-types -context=1 io.Writer

sub-types-flags:
`)
	printFlagDefaults(f)
}

func (t *subTypes) Run(ctx context.Context, args ...string) error {
	return t.runTypeHierarchy(ctx, t.Name(), typeHierarchySub, args)
}

func (t *TypeHierarchyFlags) runTypeHierarchy(ctx context.Context, name string, dir typeHierarchyDirection, args []string) error {
	var targetArg string
	switch len(args) {
	case 0:
		if !t.Pos.IsValid() {
			return commandLineErrorf("%s expects 1 argument (target), or 0 arguments with -pos", name)
		}
	case 1:
		targetArg = args[0]
	default:
		if t.Pos.IsValid() {
			return commandLineErrorf("%s with -pos expects 0 or 1 argument (target)", name)
		}
		return commandLineErrorf("%s expects 1 argument (target), or 0 arguments with -pos", name)
	}
	spec, err := t.parseTarget(targetArg)
	if err != nil {
		return err
	}
	if t.Context < 0 {
		return commandLineErrorf("-context must not be negative")
	}
	if t.Limit < 0 {
		return commandLineErrorf("-limit must not be negative")
	}

	cli, _, err := t.app.connect(ctx)
	if err != nil {
		return err
	}
	defer cli.terminate(ctx)

	loc, err := spec.resolveLocation(ctx, cli)
	if err != nil {
		return err
	}

	// gopls currently returns at most one item from PrepareTypeHierarchy, so no need to loop.
	items, err := cli.server.PrepareTypeHierarchy(ctx, &protocol.TypeHierarchyPrepareParams{
		TextDocumentPositionParams: protocol.LocationTextDocumentPositionParams(loc),
	})
	if err != nil {
		return err
	}
	if len(items) == 0 {
		if spec.query != "" {
			return fmt.Errorf("type declaration not found for %q", spec.query)
		}
		return fmt.Errorf("type declaration not found at %v", spec.pos)
	}

	var (
		relItems []protocol.TypeHierarchyItem
		relation string
		plural   string
	)
	switch dir {
	case typeHierarchySuper:
		relation = "implements"
		plural = "supertypes"
		relItems, err = cli.server.Supertypes(ctx, &protocol.TypeHierarchySupertypesParams{Item: items[0]})
	case typeHierarchySub:
		relation = "implemented-by"
		plural = "subtypes"
		relItems, err = cli.server.Subtypes(ctx, &protocol.TypeHierarchySubtypesParams{Item: items[0]})
	}
	if err != nil {
		return err
	}

	// Sort by location and apply -limit before reading files.
	slices.SortFunc(relItems, func(a, b protocol.TypeHierarchyItem) int {
		if d := protocol.CompareLocation(a.URI.Location(typeHierarchyRange(a)), b.URI.Location(typeHierarchyRange(b))); d != 0 {
			return d
		}
		if d := cmp.Compare(a.Detail, b.Detail); d != 0 {
			return d
		}
		return cmp.Compare(a.Name, b.Name)
	})
	total := len(relItems)
	if t.Limit > 0 && len(relItems) > t.Limit {
		relItems = relItems[:t.Limit]
	}

	types := make([]typeHierarchyItemJSON, 0, len(relItems))
	for _, ri := range relItems {
		f := cli.getFile(ri.URI)
		if f.err != nil {
			return f.err
		}
		sp, err := f.rangeSpan(typeHierarchyRange(ri))
		if err != nil {
			return err
		}
		name := ri.Name
		if ri.Detail != "" && ri.Detail != "builtin" {
			name = ri.Detail + "." + ri.Name
		}
		kind := "concrete"
		if ri.Kind == protocol.Interface {
			kind = "interface"
		}
		item := typeHierarchyItemJSON{
			Name:     name,
			Kind:     kind,
			Relation: relation,
			Location: sp,
		}
		if t.Context > 0 {
			item.Context = extractContext(f.mapper.Content, sp, t.Context)
		}
		types = append(types, item)
	}

	result := &typeHierarchyJSON{
		Types: types,
		Total: total,
	}
	if t.JSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "\t")
		return enc.Encode(result)
	}
	if len(result.Types) == 0 {
		fmt.Printf("no %s found\n", plural)
		return nil
	}
	for _, item := range result.Types {
		fmt.Printf("%s %s %s (%s)\n", item.Location, item.Relation, item.Name, item.Kind)
		printContext(item.Location, item.Context, t.Context, "\t")
	}
	if len(result.Types) < result.Total {
		fmt.Printf("(showing %d of %d %s)\n", len(result.Types), result.Total, plural)
	}
	return nil
}

func typeHierarchyRange(item protocol.TypeHierarchyItem) protocol.Range {
	if item.SelectionRange != (protocol.Range{}) {
		return item.SelectionRange
	}
	return item.Range
}
