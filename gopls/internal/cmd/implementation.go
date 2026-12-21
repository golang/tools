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
	"slices"

	"golang.org/x/tools/gopls/internal/protocol"
)

// implementationsJSON is the result of an 'implementation' query.
type implementationsJSON struct {
	Implementations []implementationJSON `json:"implementations"`
	Total           int                  `json:"total"` // number of implementations found, before applying -limit
}

type implementationJSON struct {
	Location span   `json:"location"`
	Context  string `json:"context,omitempty"` // Surrounding code context (present if -context > 0)
}

// implementation implements the implementation verb for gopls
type implementation struct {
	TargetQueryFlags
	app *application

	Context int  `flag:"context" help:"number of lines of surrounding code context to print around each result (inclusive of the result's line, so 1 prints just the matching line)"`
	Limit   int  `flag:"limit" help:"maximum number of results to return (0 means no limit)"`
	JSON    bool `flag:"json" help:"emit output in JSON format"`
}

func (i *implementation) Name() string   { return "implementation" }
func (i *implementation) Parent() string { return i.app.Name() }
func (i *implementation) Usage() string  { return "[implementation-flags] [<target>]" }
func (i *implementation) ShortHelp() string {
	return "display selected identifier's implementation"
}
func (i *implementation) DetailedHelp(f *flag.FlagSet) {
	fmt.Fprint(f.Output(), `
Lists the implementations of an interface type or method, or the
interfaces implemented by a concrete type or method.

Each result is printed as its location. If there are no results,
"no implementations found" is printed instead (with -json, the list of
implementations is empty). If -limit truncates the results, a final line
reports how many were shown out of the total (with -json, see the "total"
field).

The target may be specified by symbol name (resolved via -pkg / -pos) or
by a file position with -pos (omitting <target>).

Examples:
	$ gopls implementation io.Writer
	$ gopls implementation example.com/a.T.String
	$ gopls implementation -pkg example.com/a T.String
	$ gopls implementation -pos helper/helper.go:8:6
	$ gopls implementation -pos helper/helper.go:#53
	$ gopls implementation -context=1 io.Writer

implementation-flags:
`)
	printFlagDefaults(f)
}

func (i *implementation) Run(ctx context.Context, args ...string) error {
	var targetArg string
	switch len(args) {
	case 0:
		if !i.Pos.IsValid() {
			return commandLineErrorf("implementation expects 1 argument (target), or 0 arguments with -pos")
		}
	case 1:
		targetArg = args[0]
	default:
		if i.Pos.IsValid() {
			return commandLineErrorf("implementation with -pos expects 0 or 1 argument (target)")
		}
		return commandLineErrorf("implementation expects 1 argument (target), or 0 arguments with -pos")
	}
	spec, err := i.parseTarget(targetArg)
	if err != nil {
		return err
	}
	if i.Context < 0 {
		return commandLineErrorf("-context must not be negative")
	}
	if i.Limit < 0 {
		return commandLineErrorf("-limit must not be negative")
	}

	cli, _, err := i.app.connect(ctx)
	if err != nil {
		return err
	}
	defer cli.terminate(ctx)

	loc, err := spec.resolveLocation(ctx, cli)
	if err != nil {
		return err
	}

	p := protocol.ImplementationParams{
		TextDocumentPositionParams: protocol.LocationTextDocumentPositionParams(loc),
	}
	locations, err := cli.server.Implementation(ctx, &p)
	if err != nil {
		return err
	}

	// Sort and apply -limit before reading files.
	slices.SortFunc(locations, protocol.CompareLocation)
	total := len(locations)
	if i.Limit > 0 && len(locations) > i.Limit {
		locations = locations[:i.Limit]
	}

	impls := make([]implementationJSON, 0, len(locations))
	for _, l := range locations {
		f := cli.getFile(l.URI)
		if f.err != nil {
			return f.err
		}
		// convert location to span for user-friendly 1-indexed line
		// and column numbers
		span, err := f.locationSpan(l)
		if err != nil {
			return err
		}
		impl := implementationJSON{Location: span}
		if i.Context > 0 {
			impl.Context = extractContext(f.mapper.Content, span, i.Context)
		}
		impls = append(impls, impl)
	}

	result := &implementationsJSON{
		Implementations: impls,
		Total:           total,
	}
	if i.JSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "\t")
		return enc.Encode(result)
	}
	if len(result.Implementations) == 0 {
		fmt.Println("no implementations found")
		return nil
	}
	for _, impl := range result.Implementations {
		fmt.Println(impl.Location)
		printContext(impl.Location, impl.Context, i.Context, "\t")
	}
	if len(result.Implementations) < result.Total {
		fmt.Printf("(showing %d of %d implementations)\n",
			len(result.Implementations), result.Total)
	}
	return nil
}
