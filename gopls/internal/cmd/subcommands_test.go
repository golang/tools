// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"testing"

	"github.com/google/go-cmp/cmp"
)

type fakeCmd struct {
	subcommands
	name string
	err  error
}

func (c *fakeCmd) Name() string      { return c.name }
func (c *fakeCmd) ShortHelp() string { return "help for " + c.name }
func (c *fakeCmd) Run(ctx context.Context, args ...string) error {
	if len(c.subcommands) > 0 {
		return c.subcommands.Run(ctx, args...)
	}
	return c.err
}

func TestSubcommands(t *testing.T) {
	t.Parallel()

	// Non-commandLineError values are returned unwrapped.
	plain := errors.New("boom")
	if got := (subcommands{&fakeCmd{name: "plain", err: plain}}).Run(t.Context(), "plain"); got != plain {
		t.Errorf("Run() = %v, want %v", got, plain)
	}

	// commandLineError wraps once with the failing subcommand (leaf or mid), not an outer parent.
	leaf := &fakeCmd{name: "leaf", err: commandLineErrorf("bad args")}
	mid := &fakeCmd{name: "mid", subcommands: subcommands{leaf}}
	for _, tc := range []struct {
		subs subcommands
		args []string
		want command
	}{
		{subcommands{leaf}, []string{"leaf"}, leaf},
		{subcommands{mid}, []string{"mid"}, mid},
		{subcommands{mid}, []string{"mid", "leaf"}, leaf},
	} {
		err := tc.subs.Run(t.Context(), tc.args...)
		if se, ok := errors.AsType[*subcommandLineError](err); !ok || se.cmd != tc.want {
			t.Errorf("Run(%v) = %T (%v), want *subcommandLineError for %q", tc.args, err, err, tc.want.Name())
		}
	}

	// DetailedHelp omits <name>-flags: without flags, and flushes Subcommand table before it when present.
	subs := subcommands{&fakeCmd{name: "child"}}

	const wantNoFlags = `
Subcommand:
  child  help for child
`
	var noFlags bytes.Buffer
	fs := flag.NewFlagSet("parent", flag.ContinueOnError)
	fs.SetOutput(&noFlags)
	subs.DetailedHelp(fs)
	if diff := cmp.Diff(wantNoFlags, noFlags.String()); diff != "" {
		t.Errorf("DetailedHelp(without flags) mismatch (-want +got):\n%s", diff)
	}

	const wantWithFlags = `
Subcommand:
  child  help for child

parent-flags:
  -opt=string
    	an option
`
	var withFlags bytes.Buffer
	fs = flag.NewFlagSet("parent", flag.ContinueOnError)
	fs.SetOutput(&withFlags)
	fs.String("opt", "", "an option")
	subs.DetailedHelp(fs)
	if diff := cmp.Diff(wantWithFlags, withFlags.String()); diff != "" {
		t.Errorf("DetailedHelp(with flags) mismatch (-want +got):\n%s", diff)
	}
}
