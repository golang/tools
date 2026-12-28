// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/tools/gopls/internal/protocol"
	protocolcommand "golang.org/x/tools/gopls/internal/protocol/command"
)

// moveDecl implements the move_decl verb for gopls.
type moveDecl struct {
	TargetQueryFlags
	app *application
}

func (m *moveDecl) Name() string   { return "move_decl" }
func (m *moveDecl) Parent() string { return m.app.Name() }
func (m *moveDecl) Usage() string  { return "[move_decl-flags] [<target>...] <file>" }
func (m *moveDecl) ShortHelp() string {
	return "move the targets' declarations to another file"
}
func (m *moveDecl) DetailedHelp(f *flag.FlagSet) {
	fmt.Fprint(f.Output(), `
Moves the declaration of each target (a top-level func, type, method, var, or const)
to the specified file, along with any dependent declarations that must move with
them, and updates references and imports accordingly. All targets must be declared
in the same package. The destination file and its package are created if they do
not exist. Unlike other commands that edit files, move_decl does not support the
-write, -diff, and -list flags; it always writes the edited files directly.

Examples:
	$ gopls move_decl example.com/a.Foo b/b.go
	$ gopls move_decl -pkg example.com/a Foo b/b.go
	$ gopls move_decl -pos helper/helper.go:8:6 b/b.go
	$ gopls move_decl example.com/a.Foo example.com/a.Bar b/b.go

move_decl-flags:
`)
	printFlagDefaults(f)
}

// Run moves the target declarations, updating the file(s) in place.
func (m *moveDecl) Run(ctx context.Context, args ...string) error {
	if len(args) == 0 || (len(args) == 1 && !m.Pos.IsValid()) {
		return commandLineErrorf("move_decl expects at least 2 arguments (move target(s), destination file), or 1 argument (destination file) with -pos")
	}
	targetArgs, destArg := args[:len(args)-1], args[len(args)-1]
	var specs []targetSpec
	if len(targetArgs) == 0 {
		spec, err := m.parseTarget("")
		if err != nil {
			return err
		}
		specs = []targetSpec{spec}
	} else {
		specs = make([]targetSpec, 0, len(targetArgs))
		for _, query := range targetArgs {
			spec, err := m.parseTarget(query)
			if err != nil {
				return err
			}
			specs = append(specs, spec)
		}
	}
	m.app.editFlags = &EditFlags{Write: true}

	cli, _, err := m.app.connect(ctx)
	if err != nil {
		return err
	}
	defer cli.terminate(ctx)

	var (
		locs  []protocol.Location
		names []string
	)
	for _, spec := range specs {
		loc, err := spec.resolveLocation(ctx, cli)
		if err != nil {
			return err
		}
		locs = append(locs, loc)
		if spec.query != "" {
			names = append(names, spec.query)
		} else {
			names = append(names, fmt.Sprint(spec.pos))
		}
	}
	dest, err := filepath.Abs(destArg)
	if err != nil {
		return fmt.Errorf("invalid destination file %q: %v", destArg, err)
	}

	cmd := protocolcommand.NewMoveDeclarationCommand("move declaration", protocolcommand.MoveDeclarationArgs{
		Locations:   locs,
		Destination: protocol.URIFromPath(dest),
	})
	if err := executeCommand(ctx, cli.server, cmd); err != nil {
		return fmt.Errorf("moving %s: %v", strings.Join(names, ", "), err)
	}
	return nil
}
