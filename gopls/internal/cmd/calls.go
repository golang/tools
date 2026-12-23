// Copyright 2026 The Go Authors. All rights reserved.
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

// callsJSON is the result of an 'incoming-calls' or 'outgoing-calls' query.
type callsJSON struct {
	Calls []callJSON `json:"calls"`
}

type callJSON struct {
	Name     string         `json:"name"`     // Name of the caller/callee function
	Location span           `json:"location"` // Location of the function declaration
	Sites    []callSiteJSON `json:"sites"`    // Exact call sites
}

type callSiteJSON struct {
	Location span   `json:"location"`
	Context  string `json:"context,omitempty"` // Surrounding code context (present if -context > 0)
}

// CallFlags defines flags shared by incoming-calls and outgoing-calls.
// The type is exported for flag reflection.
type CallFlags struct {
	TargetQueryFlags
	app *application

	Context int  `flag:"context" help:"number of lines of surrounding code context to print around each call site (inclusive of call line, so 1 prints just the call line)"`
	Limit   int  `flag:"limit" help:"maximum number of callers or callees to return (0 means no limit)"`
	JSON    bool `flag:"json" help:"emit output in JSON format"`
}

type callDirection uint8

const (
	callIncoming callDirection = iota
	callOutgoing
)

// incomingCalls implements the incoming-calls verb for gopls.
type incomingCalls struct {
	CallFlags
}

func (c *incomingCalls) Name() string      { return "incoming-calls" }
func (c *incomingCalls) Parent() string    { return c.app.Name() }
func (c *incomingCalls) Usage() string     { return "[incoming-calls-flags] [<target>]" }
func (c *incomingCalls) ShortHelp() string { return "display direct callers of a function" }
func (c *incomingCalls) DetailedHelp(f *flag.FlagSet) {
	fmt.Fprint(f.Output(), `
Traces direct callers of the target function (1 level), sorted by caller
declaration location. Each caller is printed as its declaration location
and name, followed by indented call-site locations inside that caller
(and optional context lines).

Examples:
	$ gopls incoming-calls example.com/a.Foo
	$ gopls incoming-calls -pkg example.com/a -context=1 Foo
	$ gopls incoming-calls -pos helper/helper.go:8:6

incoming-calls-flags:
`)
	printFlagDefaults(f)
}

func (c *incomingCalls) Run(ctx context.Context, args ...string) error {
	return c.runCalls(ctx, c.Name(), callIncoming, args)
}

// outgoingCalls implements the outgoing-calls verb for gopls.
type outgoingCalls struct {
	CallFlags
}

func (c *outgoingCalls) Name() string      { return "outgoing-calls" }
func (c *outgoingCalls) Parent() string    { return c.app.Name() }
func (c *outgoingCalls) Usage() string     { return "[outgoing-calls-flags] [<target>]" }
func (c *outgoingCalls) ShortHelp() string { return "display direct callees of a function" }
func (c *outgoingCalls) DetailedHelp(f *flag.FlagSet) {
	fmt.Fprint(f.Output(), `
Traces direct callees of the target function (1 level), sorted by callee
declaration location. Each callee is printed as its declaration location
and name, followed by indented call-site locations inside the target
function where it is called (and optional context lines).

Examples:
	$ gopls outgoing-calls example.com/a.Foo
	$ gopls outgoing-calls -pkg example.com/a -context=1 Foo
	$ gopls outgoing-calls -pos helper/helper.go:8:6

outgoing-calls-flags:
`)
	printFlagDefaults(f)
}

func (c *outgoingCalls) Run(ctx context.Context, args ...string) error {
	return c.runCalls(ctx, c.Name(), callOutgoing, args)
}

func (c *CallFlags) runCalls(ctx context.Context, name string, dir callDirection, args []string) error {
	var targetArg string
	switch len(args) {
	case 0:
		if !c.Pos.IsValid() {
			return commandLineErrorf("%s expects 1 argument (target), or 0 arguments with -pos", name)
		}
	case 1:
		targetArg = args[0]
	default:
		if c.Pos.IsValid() {
			return commandLineErrorf("%s with -pos expects 0 or 1 argument (target)", name)
		}
		return commandLineErrorf("%s expects 1 argument (target), or 0 arguments with -pos", name)
	}
	spec, err := c.parseTarget(targetArg)
	if err != nil {
		return err
	}
	if c.Context < 0 {
		return commandLineErrorf("-context must not be negative")
	}
	if c.Limit < 0 {
		return commandLineErrorf("-limit must not be negative")
	}

	cli, _, err := c.app.connect(ctx)
	if err != nil {
		return err
	}
	defer cli.terminate(ctx)

	loc, err := spec.resolveLocation(ctx, cli)
	if err != nil {
		return err
	}

	callItems, err := cli.server.PrepareCallHierarchy(ctx, &protocol.CallHierarchyPrepareParams{
		TextDocumentPositionParams: protocol.LocationTextDocumentPositionParams(loc),
	})
	if err != nil {
		return err
	}
	if len(callItems) == 0 {
		if spec.query != "" {
			return fmt.Errorf("function declaration not found for %q", spec.query)
		}
		return fmt.Errorf("function declaration not found at %v", spec.pos)
	}

	type rawCall struct {
		item        protocol.CallHierarchyItem
		sitesURI    protocol.DocumentURI
		sitesRanges []protocol.Range
	}
	var raw []rawCall
	for _, item := range callItems {
		switch dir {
		case callIncoming:
			incomingRes, err := cli.server.IncomingCalls(ctx, &protocol.CallHierarchyIncomingCallsParams{Item: item})
			if err != nil {
				return err
			}
			for _, call := range incomingRes {
				// Per LSP, CallHierarchyIncomingCall.FromRanges is relative to call.From.URI.
				raw = append(raw, rawCall{
					item:        call.From,
					sitesURI:    call.From.URI,
					sitesRanges: call.FromRanges,
				})
			}
		case callOutgoing:
			outgoingRes, err := cli.server.OutgoingCalls(ctx, &protocol.CallHierarchyOutgoingCallsParams{Item: item})
			if err != nil {
				return err
			}
			for _, call := range outgoingRes {
				// Per LSP, CallHierarchyOutgoingCall.FromRanges is relative to item.URI.
				raw = append(raw, rawCall{
					item:        call.To,
					sitesURI:    item.URI,
					sitesRanges: call.FromRanges,
				})
			}
		}
	}

	// Sort and apply -limit before reading files for range conversion and context.
	slices.SortFunc(raw, func(a, b rawCall) int {
		return protocol.CompareLocation(a.item.URI.Location(a.item.Range), b.item.URI.Location(b.item.Range))
	})
	if c.Limit > 0 && len(raw) > c.Limit {
		raw = raw[:c.Limit]
	}

	calls := make([]callJSON, 0, len(raw))
	for _, rc := range raw {
		cj, err := buildCallJSON(cli, rc.item, rc.sitesURI, rc.sitesRanges, c.Context)
		if err != nil {
			return err
		}
		calls = append(calls, cj)
	}

	result := &callsJSON{Calls: calls}
	if c.JSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "\t")
		return enc.Encode(result)
	}
	for _, call := range result.Calls {
		fmt.Printf("%s %s\n", call.Location, call.Name)
		for _, site := range call.Sites {
			fmt.Printf("\t%s\n", site.Location)
			printContext(site.Location, site.Context, c.Context, "\t\t")
		}
	}
	return nil
}

func buildCallJSON(cli *cli, item protocol.CallHierarchyItem, sitesURI protocol.DocumentURI, sitesRanges []protocol.Range, contextLines int) (callJSON, error) {
	itemFile := cli.getFile(item.URI)
	if itemFile.err != nil {
		return callJSON{}, itemFile.err
	}
	itemSpan, err := itemFile.rangeSpan(item.Range)
	if err != nil {
		return callJSON{}, err
	}

	sites := make([]callSiteJSON, 0, len(sitesRanges))
	if len(sitesRanges) > 0 {
		sitesFile := cli.getFile(sitesURI)
		if sitesFile.err != nil {
			return callJSON{}, sitesFile.err
		}
		for _, rng := range sitesRanges {
			sp, err := sitesFile.rangeSpan(rng)
			if err != nil {
				return callJSON{}, err
			}
			var siteContext string
			if contextLines > 0 {
				siteContext = extractContext(sitesFile.mapper.Content, sp, contextLines)
			}
			sites = append(sites, callSiteJSON{
				Location: sp,
				Context:  siteContext,
			})
		}
		slices.SortFunc(sites, func(a, b callSiteJSON) int {
			return compare(a.Location, b.Location)
		})
	}

	return callJSON{
		Name:     item.Name,
		Location: itemSpan,
		Sites:    sites,
	}, nil
}
