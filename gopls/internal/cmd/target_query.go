// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"context"
	"fmt"
	"strings"

	"golang.org/x/tools/gopls/internal/protocol"
	protocolcommand "golang.org/x/tools/gopls/internal/protocol/command"
)

// TargetQueryFlags defines the set of flags for subcommands that take a target query param
type TargetQueryFlags struct {
	Pkg string       `flag:"pkg" help:"scopes the query to a specific package, resolving ambiguities in versioned package paths (for example, gopkg.in/yaml.v3) or vanity domains."`
	Pos locationFlag `flag:"pos" help:"targets a file span; if no target query is provided, this must be a single position."`
}

// targetSpec is a validated target ready to resolve to a [protocol.Location].
//
// If query is empty, pos is a direct file position.
// Otherwise, query is a symbol query optionally scoped by pkg or pos (never both).
type targetSpec struct {
	pos   span
	pkg   string
	query string
}

// String returns the query string (omitting pkg/pos scoping), or the formatted
// position when query is empty.
func (s targetSpec) String() string {
	if s.query != "" {
		return s.query
	}
	return fmt.Sprint(s.pos)
}

// parseTargetArgs validates a single optional leading <target> argument
// (optional when -pos is set) followed by len(extra) trailing positional
// arguments, and returns the parsed targetSpec and trailing args.
//
// extra names the trailing arguments for usage error messages, e.g.
//
//	spec, _, err := r.parseTargetArgs(r.Name(), args)              // references
//	spec, rest, err := r.parseTargetArgs(r.Name(), args, "new name") // rename
func (f TargetQueryFlags) parseTargetArgs(cmdName string, args []string, extra ...string) (targetSpec, []string, error) {
	specs, rest, err := f.parseTargets(cmdName, args, false, extra)
	if err != nil {
		return targetSpec{}, nil, err
	}
	return specs[0], rest, nil
}

// parseMultiTargetArgs validates one or more leading <target> arguments (zero
// or more when -pos is set) followed by len(extra) trailing positional
// arguments, and returns the parsed targetSpecs and trailing args.
//
// extra names the trailing arguments for usage error messages, e.g.
//
//	specs, rest, err := m.parseMultiTargetArgs(m.Name(), args, "destination file")
func (f TargetQueryFlags) parseMultiTargetArgs(cmdName string, args []string, extra ...string) ([]targetSpec, []string, error) {
	return f.parseTargets(cmdName, args, true, extra)
}

func (f TargetQueryFlags) parseTargets(cmdName string, args []string, multi bool, extra []string) ([]targetSpec, []string, error) {
	n := len(extra)
	tooFew := len(args) < n || (len(args) == n && !f.Pos.IsValid())
	tooMany := !multi && len(args) > n+1
	if tooFew || tooMany {
		return nil, nil, targetArgCountError(cmdName, f.Pos.IsValid(), multi, extra)
	}

	targetArgs, rest := args[:len(args)-n], args[len(args)-n:]
	if len(targetArgs) == 0 {
		// f.Pos.IsValid() is guaranteed here by the tooFew check above.
		targetArgs = []string{""}
	}
	if len(targetArgs) > 1 && f.Pos.IsPoint() {
		if f.Pkg != "" {
			return nil, nil, commandLineErrorf("cannot use -pkg with -pos")
		}
		return nil, nil, commandLineErrorf("-pos with multiple target arguments cannot be a single point; specify a file or range")
	}
	specs := make([]targetSpec, 0, len(targetArgs))
	for _, arg := range targetArgs {
		spec, err := f.parseTarget(arg)
		if err != nil {
			return nil, nil, err
		}
		specs = append(specs, spec)
	}
	return specs, rest, nil
}

func targetArgCountError(cmdName string, hasPos, multi bool, extra []string) error {
	targetLabel := "target"
	if multi {
		targetLabel = "target(s)"
	}
	names := make([]string, 0, len(extra)+1)
	names = append(names, targetLabel)
	names = append(names, extra...)
	argWord := func(n int) string {
		if n == 1 {
			return "argument"
		}
		return "arguments"
	}

	if hasPos {
		if len(extra) == 0 {
			if multi {
				panic("unreachable: multi with -pos and no extra args cannot fail arg-count check")
			}
			return commandLineErrorf("%s with -pos expects 0 or 1 argument (target)", cmdName)
		}
		if multi {
			return commandLineErrorf("%s with -pos expects at least %d %s (%s)",
				cmdName, len(extra), argWord(len(extra)), strings.Join(extra, ", "))
		}
		return commandLineErrorf("%s with -pos expects %d %s (%s) or %d arguments (%s)",
			cmdName, len(extra), argWord(len(extra)), strings.Join(extra, ", "),
			len(names), strings.Join(names, ", "))
	}

	prefix := "expects"
	if multi {
		prefix = "expects at least"
	}
	if len(extra) == 0 {
		return commandLineErrorf("%s %s 1 argument (%s), or 0 arguments with -pos", cmdName, prefix, targetLabel)
	}
	return commandLineErrorf("%s %s %d arguments (%s), or %d %s (%s) with -pos",
		cmdName, prefix, len(names), strings.Join(names, ", "),
		len(extra), argWord(len(extra)), strings.Join(extra, ", "))
}

// parseTarget validates the target flags in f together with an optional
// positional <target> argument (empty when omitted).
//
// Supported forms:
//
//	gopls CMD -pkg pkg Symbol
//	gopls CMD -pos file.go:8:6
//	gopls CMD -pos file.go Symbol
//	gopls CMD pkg.Symbol
//
// TODO: TBD whether to support position shorthand without -pos:
//
//	gopls CMD file.go:8:6
func (f TargetQueryFlags) parseTarget(targetArg string) (targetSpec, error) {
	hasPkg := f.Pkg != ""
	hasPos := f.Pos.IsValid()

	switch {
	case hasPkg && hasPos:
		return targetSpec{}, commandLineErrorf("cannot use -pkg with -pos")

	case hasPkg: // gopls CMD -pkg pkg Symbol
		if targetArg == "" {
			return targetSpec{}, commandLineErrorf("missing target argument")
		}
		return targetSpec{pkg: f.Pkg, query: targetArg}, nil

	case hasPos:
		if targetArg == "" { // gopls CMD -pos file.go:8:6
			if !f.Pos.HasPosition() && !f.Pos.HasOffset() {
				return targetSpec{}, commandLineErrorf("-pos without a target symbol requires line:col or #offset coordinates")
			}
			if !f.Pos.IsPoint() {
				return targetSpec{}, commandLineErrorf("-pos without a target symbol must be a single point, not a range")
			}
			return targetSpec{pos: f.Pos.span}, nil
		} else { // gopls CMD -pos file.go Symbol
			return targetSpec{pos: f.Pos.span, query: targetArg}, nil
		}

	default: // gopls CMD pkg.Symbol
		if targetArg == "" {
			return targetSpec{}, commandLineErrorf("missing target argument")
		}
		return targetSpec{query: targetArg}, nil
	}
}

// resolveLocation resolves s to a single [protocol.Location], either directly
// from its file span or via gopls.resolve_target.
//
// TODO(hxjiang): consider returning target with a guaranteed loc and
// best-effort pkg/name so callers can include the resolved symbol in error
// messages, especially once regex queries are supported.
func (s targetSpec) resolveLocation(ctx context.Context, cli *cli) (protocol.Location, error) {
	if s.query == "" {
		file, err := cli.openFile(ctx, s.pos.URI())
		if err != nil {
			return protocol.Location{}, err
		}
		return file.spanLocation(s.pos)
	}

	flags := TargetQueryFlags{
		Pkg: s.pkg,
		Pos: locationFlag{s.pos},
	}
	t, err := resolveSingleTarget(ctx, cli, flags, cli.wd, s.query)
	if err != nil {
		return protocol.Location{}, err
	}
	return t.loc, nil
}

type target struct {
	pkg  string
	name string
	loc  protocol.Location
}

func (t *target) qualifiedName() string {
	return fmt.Sprintf("%s.%s", t.pkg, t.name)
}

// resolveSingleTarget calls gopls.resolve_target and validates that only a single target was found.
func resolveSingleTarget(ctx context.Context, cli *cli, flags TargetQueryFlags, dir, targetQuery string) (target, error) {
	targets, err := resolveTarget(ctx, cli, flags, dir, targetQuery)
	if err != nil {
		return target{}, err
	}
	switch len(targets) {
	case 0:
		return target{}, fmt.Errorf("no targets found for query: %s", targetQuery)
	case 1:
		return targets[0], nil
	default:
		return target{}, fmt.Errorf("more than one target found for query %s: %v", targetQuery, targets)
	}
}

// resolveTarget calls gopls.resolve_target
func resolveTarget(ctx context.Context, cli *cli, flags TargetQueryFlags, dir, targetQuery string) ([]target, error) {
	var (
		searchScope = dirURI(dir) // default to the passed in directory
		searchRange protocol.Range
	)
	if flags.Pos.IsValid() {
		searchScope = flags.Pos.URI() // restrict scope to span's file.
		file, err := cli.openFile(ctx, flags.Pos.URI())
		if err != nil {
			return nil, err
		}
		searchRange, err = file.spanRange(flags.Pos.span)
		if err != nil {
			return nil, err
		}
	}

	params := protocolcommand.ResolveTargetParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: searchScope},
		PkgScope:     flags.Pkg,
		Range:        searchRange,
		Target:       targetQuery,
	}
	cmd := protocolcommand.NewResolveTargetCommand("resolve target", params)
	resolveTargetResult, err := executeCommandResult[protocolcommand.ResolveTargetResult](ctx, cli.server, cmd)
	if err != nil {
		return nil, err
	}
	targets := make([]target, len(resolveTargetResult.Matches))
	for i, m := range resolveTargetResult.Matches {
		targets[i] = target{
			pkg:  m.Package,
			name: m.Name,
			loc:  m.Location,
		}
	}
	return targets, nil
}

// dirURI returns a DocumentUri ending with a '/'. This is to help
// resolve_target know that we are sending it a directory.
func dirURI(dir string) protocol.DocumentURI {
	uri := protocol.URIFromPath(dir)
	return protocol.DocumentURI(strings.TrimSuffix(string(uri), "/") + "/")
}
