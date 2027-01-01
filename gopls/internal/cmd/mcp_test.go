// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	goplsmcp "golang.org/x/tools/gopls/internal/mcp"
	"golang.org/x/tools/gopls/internal/test/integration/fake"
	"golang.org/x/tools/gopls/internal/vulncheck/vulntest"
	"golang.org/x/tools/internal/testenv"
	"golang.org/x/tools/txtar"
)

func TestMCPCommandStdio(t *testing.T) {
	// Test that the headless MCP subcommand works, and recognizes file changes.
	testenv.NeedsExec(t) // stdio transport uses execve(2)
	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a.go --
package p

const A = 1

-- b.go --
package p

const B = 2
`)

	goplsCmd := exec.Command(os.Args[0], "mcp")
	goplsCmd.Env = append(os.Environ(), "ENTRYPOINT=goplsMain")
	goplsCmd.Dir = tree
	goplsCmd.Stderr = t.Output() // to debug https://go.dev/issue/77334

	ctx := t.Context()
	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "v0.0.1"}, nil)
	mcpSession, err := client.Connect(ctx, &mcp.CommandTransport{Command: goplsCmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := mcpSession.Close(); err != nil {
			// TODO(mkalil): Logf instead of Errof is a workaround for a
			// potential mcp shutdown race:
			// https://github.com/modelcontextprotocol/go-sdk/issues/855
			t.Logf("closing MCP connection: %v", err)
		}
	}()
	var (
		tool = "go_diagnostics"
		args = map[string]any{"files": []string{filepath.Join(tree, "a.go")}}
	)
	// On the first diagnostics call, there should be no diagnostics.
	{
		// Match on a substring of the expected output from the context tool.
		res, err := mcpSession.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		got := resultText(t, res)
		want := "No diagnostics"
		if !strings.Contains(got, want) {
			t.Errorf("CallTool(%s, %v) = %v, want containing %q", tool, args, got, want)
		}
	}
	// Now, create a duplicate diagnostic in "b.go", and expect that the headless
	// MCP server detects the file change. In order to guarantee that the change
	// is detected, sleep long to ensure a different mtime.
	time.Sleep(100 * time.Millisecond)
	newContent := "package p\n\nconst A = 2\n"
	if err := os.WriteFile(filepath.Join(tree, "b.go"), []byte(newContent), 0666); err != nil {
		t.Fatal(err)
	}
	{
		res, err := mcpSession.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		got := resultText(t, res)
		want := "redeclared"
		if !strings.Contains(got, want) {
			t.Errorf("CallTool(%s, %v) = %v, want containing %q", tool, args, got, want)
		}
	}
}

func TestMCPCommandNestedModules(t *testing.T) {
	// Test that a headless MCP server started above several modules analyzes
	// each file in its own module, and notices changes there (golang/go#76291).
	testenv.NeedsExec(t) // stdio transport uses execve(2)
	tree := writeTree(t, `
-- one/go.mod --
module example.com/one
go 1.18

-- one/a.go --
package one

import "example.com/one/sub"

var _ = sub.One

-- one/sub/sub.go --
package sub

const One = 1

-- two/go.mod --
module example.com/two
go 1.18

-- two/a.go --
package two

import "example.com/two/sub"

var _ = sub.Two

-- two/sub/sub.go --
package sub

const Two = 2
`)
	call := startMCP(t, tree)
	one, two := filepath.Join(tree, "one", "a.go"), filepath.Join(tree, "two", "a.go")

	call("go_workspace", nil, "not a Go workspace")
	call("go_file_context", map[string]any{"file": one}, `"example.com/one"`)
	call("go_diagnostics", map[string]any{"files": []string{one}}, "No diagnostics")
	call("go_diagnostics", map[string]any{"files": []string{one, two}}, "No diagnostics")
	call("go_file_context", map[string]any{"file": filepath.Join("two", "a.go")}, `"example.com/two"`) // relative

	// Another name for the directory of a loaded module.
	if link := filepath.Join(tree, "link"); os.Symlink(filepath.Join(tree, "one"), link) == nil {
		call("go_diagnostics", map[string]any{"files": []string{filepath.Join(link, "a.go")}}, "No diagnostics")
	}
	call("go_workspace", map[string]any{"dir": filepath.Join(tree, "two", "sub")}, "(module example.com/two)")

	// Requests that don't name a file use the most recently used module.
	writeFile(t, filepath.Join(tree, "two", "new.go"), "package two\n\nvar _ = undefinedInTwo\n")
	call("go_diagnostics", nil, "undefinedInTwo")
	call("go_package_api", map[string]any{"packagePaths": []string{"example.com/two/sub"}}, "Two")

	// Changes outside the most recently used module are noticed too.
	writeFile(t, filepath.Join(tree, "one", "sub", "sub.go"), "package sub\n")
	call("go_diagnostics", map[string]any{"files": []string{one}}, "undefined: sub.One")
}

func TestMCPCommandNewModule(t *testing.T) {
	// Test that a module created after the server started is recognized.
	testenv.NeedsExec(t) // stdio transport uses execve(2)
	tree := t.TempDir()
	call := startMCP(t, tree)

	file := filepath.Join(tree, "a.go")
	writeFile(t, filepath.Join(tree, "go.mod"), "module example.com/new\n\ngo 1.18\n")
	writeFile(t, file, "package a\n\nvar _ = undefinedName\n")
	call("go_workspace", nil, "(module example.com/new)")
	call("go_diagnostics", map[string]any{"files": []string{file}}, "undefinedName")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(tree, "b.go"), "package a\n")
	call("go_diagnostics", nil, "No diagnostics")
}

func TestMCPCommandGoWork(t *testing.T) {
	// Test that a headless MCP server tracks changes to the set of modules in a
	// workspace, including modules outside the directory of the go.work file.
	testenv.NeedsExec(t) // stdio transport uses execve(2)
	tree := writeTree(t, `
-- work/go.work --
go 1.18

use ./a

-- work/a/go.mod --
module example.com/a
go 1.18

-- work/a/a.go --
package a

-- b/go.mod --
module example.com/b
go 1.18

-- b/b.go --
package b
`)
	call := startMCP(t, tree)

	// The go.work directory itself is not in a module.
	work := filepath.Join(tree, "work")
	call("go_workspace", map[string]any{"dir": work}, "(module example.com/a)")
	writeFile(t, filepath.Join(work, "a", "new.go"), "package a\n\nvar _ = undefinedInA\n")
	call("go_diagnostics", nil, "undefinedInA")

	// Changing go.work replaces the view, which remains the default.
	writeFile(t, filepath.Join(work, "go.work"), "go 1.18\n\nuse (\n\t./a\n\t../b\n)\n")
	call("go_workspace", map[string]any{"dir": filepath.Join(tree, "b")}, "(module example.com/a)")
	call("go_diagnostics", nil, "undefinedInA")
	writeFile(t, filepath.Join(tree, "b", "b.go"), "package b\n\nvar _ = undefinedInB\n")
	call("go_diagnostics", nil, "undefinedInB")

	// If the current project is removed, don't silently use another.
	writeFile(t, filepath.Join(work, "go.work"), "go 1.18\n\nuse ./a\n")
	call("go_diagnostics", nil, "no longer loaded")
	call("go_workspace", map[string]any{"dir": work}, "(module example.com/a)")
	call("go_diagnostics", nil, "undefinedInA")

	// The removal of another project doesn't prevent updates.
	tmp := filepath.Join(tree, "tmp")
	if err := os.Mkdir(tmp, 0777); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(tmp, "go.mod"), "module example.com/tmp\n\ngo 1.18\n")
	call("go_workspace", map[string]any{"dir": tmp}, "(module example.com/tmp)")
	if err := os.RemoveAll(tmp); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(work, "go.work"), "go 1.18\n\nuse (\n\t./a\n\t../b\n)\n")
	call("go_workspace", map[string]any{"dir": work}, "(module example.com/b)")
}

func TestMCPCommandNewGoWork(t *testing.T) {
	// Test that a go.work file created above loaded modules is noticed.
	testenv.NeedsExec(t) // stdio transport uses execve(2)
	const files = `
-- repo/a/go.mod --
module example.com/a
go 1.18
-- repo/a/a.go --
package a
-- repo/b/go.mod --
module example.com/b
go 1.18
-- repo/b/b.go --
package b

const X = 1
`
	for _, start := range []string{".", "repo/a"} {
		t.Run(start, func(t *testing.T) {
			tree := writeTree(t, files)
			call := startMCP(t, filepath.Join(tree, start))
			a, b := filepath.Join(tree, "repo", "a", "a.go"), filepath.Join(tree, "repo", "b", "b.go")
			call("go_diagnostics", map[string]any{"files": []string{a, b}}, "No diagnostics")

			work := filepath.Join(tree, "repo", "go.work")
			writeFile(t, work, "go 1.18\n\nuse (\n\t./a\n\t./b\n)\n")
			writeFile(t, a, "package a\n\nimport \"example.com/b\"\n\nvar _ = b.X\n")
			call("go_diagnostics", map[string]any{"files": []string{a}}, "No diagnostics")
			got := call("go_workspace", map[string]any{"dir": filepath.Dir(work)}, "(module example.com/b)")
			if n := strings.Count(got, "is in the go workspace defined by"); n != 1 {
				t.Errorf("go_workspace described %d workspaces, want 1:\n%s", n, got)
			}

			if err := os.Remove(work); err != nil {
				t.Fatal(err)
			}
			call("go_diagnostics", map[string]any{"files": []string{a}}, "could not import example.com/b")
			call("go_file_context", map[string]any{"file": b}, `"example.com/b"`)
		})
	}
}

func TestMCPCommandReplace(t *testing.T) {
	// Test that changes to a replacement module outside the main modules are
	// noticed, whether go.mod or go.work replaces it.
	testenv.NeedsExec(t) // stdio transport uses execve(2)
	const files = `
-- mod/go.mod --
module example.com/mod
go 1.18
require example.com/lib v0.0.0
replace example.com/lib => ../lib
-- mod/a.go --
package mod

import "example.com/lib"

var _ = lib.X
-- work/go.work --
go 1.18
use ./m
replace example.com/lib => ../lib
-- work/m/go.mod --
module example.com/m
go 1.18
require example.com/lib v0.0.0
-- work/m/m.go --
package m

import "example.com/lib"

var _ = lib.X
-- lib/go.mod --
module example.com/lib
go 1.18
-- lib/lib.go --
package lib

const X = 1
`
	for _, start := range []string{"mod", "work"} {
		t.Run(start, func(t *testing.T) {
			tree := writeTree(t, files)
			call := startMCP(t, filepath.Join(tree, start))
			call("go_diagnostics", nil, "No diagnostics")
			writeFile(t, filepath.Join(tree, "lib", "lib.go"), "package lib\n")
			call("go_diagnostics", nil, "undefined: lib.X")
			writeFile(t, filepath.Join(tree, "lib", "new.go"), "package lib\n\nconst X = 1\n")
			call("go_diagnostics", nil, "No diagnostics")
		})
	}
}

func TestMCPCommandSymlink(t *testing.T) {
	// Test that a module that is in a workspace, but not below the directory of
	// its go.work file, is recognized by another name.
	testenv.NeedsExec(t) // stdio transport uses execve(2)
	tree := writeTree(t, `
-- work/go.work --
go 1.18

use (
	./a
	../b
)
-- work/a/go.mod --
module example.com/a
go 1.18
-- work/a/a.go --
package a
-- b/go.mod --
module example.com/b
go 1.18
-- b/b.go --
package b

import _ "example.com/a"
`)
	link := filepath.Join(tree, "link")
	if err := os.Symlink(filepath.Join(tree, "b"), link); err != nil {
		t.Skip(err)
	}
	call := startMCP(t, filepath.Join(tree, "work"))
	call("go_diagnostics", map[string]any{"files": []string{filepath.Join(link, "b.go")}}, "No diagnostics")
}

func TestMCPCommandNotInModule(t *testing.T) {
	// Test calls that name a directory that is not in a module.
	testenv.NeedsExec(t) // stdio transport uses execve(2)
	tree := writeTree(t, `
-- adhoc/x.go --
package x

var _ = undefinedInAdHoc
-- plain/README --
-- a/go.mod --
module example.com/a
go 1.18
-- a/a.go --
package a

var _ = undefinedInModule
`)
	adhoc := filepath.Join(tree, "adhoc")
	call := startMCP(t, adhoc)
	call("go_diagnostics", nil, "undefinedInAdHoc")
	call("go_workspace", map[string]any{"dir": filepath.Join(tree, "a")}, "(module example.com/a)")
	call("go_diagnostics", nil, "undefinedInModule")

	// A directory without Go code isn't described as another project,
	// and doesn't affect the default.
	call("go_workspace", map[string]any{"dir": filepath.Join(tree, "plain")}, "not a Go workspace")
	call("go_diagnostics", nil, "undefinedInModule")

	// The initial directory becomes the default again.
	call("go_workspace", map[string]any{"dir": adhoc}, "ad-hoc Go package")
	call("go_diagnostics", nil, "undefinedInAdHoc")
}

func TestMCPCommandFileOrder(t *testing.T) {
	// Test that go_diagnostics loads the projects of all files before it chooses
	// a view for each: here, b is in a workspace that is found only through a.
	testenv.NeedsExec(t) // stdio transport uses execve(2)
	tree := writeTree(t, `
-- work/go.work --
go 1.18

use (
	./a
	../b
)
-- work/a/go.mod --
module example.com/a
go 1.18
-- work/a/a.go --
package a
-- b/go.mod --
module example.com/b
go 1.18
-- b/b.go --
package b

import _ "example.com/a"
`)
	call := startMCP(t, tree)
	call("go_diagnostics", map[string]any{"files": []string{
		filepath.Join(tree, "b", "b.go"),
		filepath.Join(tree, "work", "a", "a.go"),
	}}, "No diagnostics")
}

func TestMCPCommandNewPackage(t *testing.T) {
	// Test that packages and nested modules created after a module was loaded
	// are recognized.
	testenv.NeedsExec(t) // stdio transport uses execve(2)
	tree := writeTree(t, `
-- go.mod --
module example.com/outer
go 1.18

-- a.go --
package a
`)
	call := startMCP(t, tree)
	call("go_diagnostics", nil, "No diagnostics")

	for _, dir := range []string{"p", "nested"} {
		if err := os.Mkdir(filepath.Join(tree, dir), 0777); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(tree, "p", "p.go"), "package p\n\nvar _ = undefinedInP\n")
	call("go_diagnostics", nil, "undefinedInP")

	if err := os.Mkdir(filepath.Join(tree, "s"), 0777); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(tree, "s", "s.go"), "package s\n\nfunc FindMe() {}\n")
	call("go_search", map[string]any{"query": "FindMe"}, "FindMe (Function in")

	nested := filepath.Join(tree, "nested", "n.go")
	writeFile(t, filepath.Join(tree, "nested", "go.mod"), "module example.com/nested\n\ngo 1.18\n")
	writeFile(t, nested, "package nested\n\nvar _ = undefinedInNested\n")
	call("go_file_context", map[string]any{"file": nested}, `"example.com/nested"`)
	call("go_diagnostics", nil, "undefinedInNested")

	// A nested workspace takes precedence over the enclosing module.
	for _, dir := range []string{"ws", "ws/m"} {
		if err := os.Mkdir(filepath.Join(tree, dir), 0777); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(tree, "ws", "go.work"), "go 1.18\n\nuse ./m\n")
	writeFile(t, filepath.Join(tree, "ws", "m", "go.mod"), "module example.com/m\n\ngo 1.18\n")
	writeFile(t, filepath.Join(tree, "ws", "m", "m.go"), "package m\n\nvar _ = undefinedInM\n")
	call("go_workspace", map[string]any{"dir": filepath.Join(tree, "ws")}, "(module example.com/m)")
	call("go_diagnostics", nil, "undefinedInM")

	// A file that becomes buildable is noticed too.
	if err := os.Mkdir(filepath.Join(tree, "ws", "m", "q"), 0777); err != nil {
		t.Fatal(err)
	}
	q := filepath.Join(tree, "ws", "m", "q", "q.go")
	writeFile(t, q, "//go:build ignore\n\npackage q\n")
	call("go_diagnostics", nil, "undefinedInM")
	writeFile(t, q, "package q\n\nvar _ = undefinedInQ\n")
	call("go_diagnostics", nil, "undefinedInQ")
}

func TestMCPCommandCancel(t *testing.T) {
	// Test that cancelling a call that is loading a module, for example because
	// the go command is waiting for the network, doesn't block other calls.
	testenv.NeedsExec(t) // stdio transport uses execve(2)
	goCmd, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
[ -e "$PWD/hang" ] && exec sleep 60
case "$*" in *worse/...*|*newpkg*) exec sleep 60;; esac # loading packages
exec '%s' "$@"
`, goCmd)
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0777); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command(filepath.Join(bin, "go"), "version").Run(); err != nil {
		t.Skipf("can't run shell scripts: %v", err)
	}
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))

	tree := writeTree(t, `
-- good/go.mod --
module example.com/good
go 1.18
-- bad/go.mod --
module example.com/bad
go 1.18
-- bad/hang --
-- other/go.mod --
module example.com/other
go 1.18
-- other/other.go --
package other
-- worse/go.mod --
module example.com/worse
go 1.18
`)
	session := connectMCP(t, tree)
	call := func(dir string, timeout time.Duration) error {
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		defer cancel()
		_, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "go_workspace",
			Arguments: map[string]any{"dir": filepath.Join(tree, dir)},
		})
		return err
	}
	for _, bad := range []string{"bad", "worse"} {
		if err := call(bad, 1*time.Second); err == nil {
			t.Fatalf("loading %s succeeded unexpectedly", bad)
		}
		// The change causes the session to update all views.
		writeFile(t, filepath.Join(tree, "good", "good.go"), "package "+bad+"\n")
		if err := call("good", 20*time.Second); err != nil {
			t.Fatalf("call after cancelling the load of %s failed: %v", bad, err)
		}
	}

	// Likewise for a new package in a module that is already loaded.
	if err := call("other", 20*time.Second); err != nil {
		t.Fatal(err)
	}
	newpkg := filepath.Join(tree, "other", "newpkg")
	if err := os.Mkdir(newpkg, 0777); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(newpkg, "p.go"), "package newpkg\n")
	diagnose := func(file string, timeout time.Duration) error {
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		defer cancel()
		_, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "go_diagnostics",
			Arguments: map[string]any{"files": []string{filepath.Join(tree, file)}},
		})
		return err
	}
	if err := diagnose("other/other.go", 1*time.Second); err == nil {
		t.Fatal("loading newpkg succeeded unexpectedly")
	}
	if err := diagnose("good/good.go", 20*time.Second); err != nil {
		t.Fatalf("call after cancelling the load of newpkg failed: %v", err)
	}
}

// startMCP starts a headless MCP server over stdio in dir. It returns a
// function that calls a tool and checks that its result contains want.
func startMCP(t *testing.T, dir string) func(tool string, args map[string]any, want string) string {
	t.Helper()
	session := connectMCP(t, dir)
	return func(tool string, args map[string]any, want string) string {
		t.Helper()
		if args == nil {
			args = map[string]any{}
		}
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		got := resultText(t, res)
		if !strings.Contains(got, want) {
			t.Errorf("CallTool(%s, %v) = %v, want containing %q", tool, args, got, want)
		}
		return got
	}
}

// connectMCP starts a headless MCP server in dir, and connects to it.
func connectMCP(t *testing.T, dir string) *mcp.ClientSession {
	t.Helper()

	goplsCmd := exec.Command(os.Args[0], "mcp")
	goplsCmd.Env = append(os.Environ(), "ENTRYPOINT=goplsMain")
	goplsCmd.Dir = dir
	goplsCmd.Stderr = t.Output()

	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "v0.0.1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.CommandTransport{Command: goplsCmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Logf("closing MCP connection: %v", err) // see TestMCPCommandStdio
		}
	})
	return session
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0666); err != nil {
		t.Fatal(err)
	}
}

func TestMCPCommandLogging(t *testing.T) {
	// Test that logging flags for headless MCP subcommand work as intended.
	testenv.NeedsExec(t) // stdio transport uses execve(2)

	tests := []struct {
		logFile  string // also the subtest name
		trace    bool
		want     string
		dontWant string
	}{
		// Under MCP 2026-07-28, the client probes server/discover rather
		// than sending the legacy initialize handshake.
		{"notrace.log", false, "stdin", "server/discover"},
		{"trace.log", true, "server/discover", ""},
	}

	dir := t.TempDir()
	for _, test := range tests {
		t.Run(test.logFile, func(t *testing.T) {
			tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a.go --
package p
`)

			logFile := filepath.Join(dir, test.logFile)
			args := []string{"mcp", "-logfile", logFile}
			if test.trace {
				args = append(args, "-rpc.trace")
			}
			goplsCmd := exec.Command(os.Args[0], args...)
			goplsCmd.Env = append(os.Environ(), "ENTRYPOINT=goplsMain")
			goplsCmd.Dir = tree
			goplsCmd.Stderr = t.Output() // to debug https://go.dev/issue/77334

			ctx := t.Context()
			client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "v0.0.1"}, nil)
			mcpSession, err := client.Connect(ctx, &mcp.CommandTransport{Command: goplsCmd}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := mcpSession.Close(); err != nil {
					// TODO(mkalil): Logf instead of Errof is a workaround for a
					// potential mcp shutdown race:
					// https://github.com/modelcontextprotocol/go-sdk/issues/855
					t.Logf("closing MCP connection: %v", err)
				}
			}()
			logs, err := os.ReadFile(logFile)
			if err != nil {
				t.Fatal(err)
			}
			if test.want != "" && !bytes.Contains(logs, []byte(test.want)) {
				t.Errorf("logs do not contain expected %q", test.want)
			}
			if test.dontWant != "" && bytes.Contains(logs, []byte(test.dontWant)) {
				t.Errorf("logs contain unexpected %q", test.dontWant)
			}
			if t.Failed() {
				t.Logf("Logs:\n%s", string(logs))
			}
		})
	}
}

func TestMCPCommandHTTP(t *testing.T) {
	testenv.NeedsExec(t)
	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18
-- a.go --
package a

import "example.com/b"

-- b/b.go --
package b

func MyFun() {}
`)
	goplsCmd := exec.Command(os.Args[0], "-v", "mcp", "-listen=localhost:0")
	goplsCmd.Env = append(os.Environ(), "ENTRYPOINT=goplsMain")
	goplsCmd.Dir = tree
	goplsCmd.Stdout = os.Stderr

	// Pipe stderr to a scanner, so that we can wait for the log message that
	// tells us the server has started.
	stderr, err := goplsCmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	// forward stdout to test output
	if err := goplsCmd.Start(); err != nil {
		t.Fatalf("starting gopls: %v", err)
	}
	defer func() {
		if err := goplsCmd.Process.Kill(); err != nil {
			t.Fatalf("killing gopls: %v", err)
		}
		// Wait for the gopls process to exit before we return and the test framework
		// attempts to clean up the temporary directory.
		// We expect an error because we killed the process.
		goplsCmd.Wait()
	}()

	// Wait for the MCP server to start listening and send the address through
	// the channel. The referenced log occurs after the connection is opened via
	// net.Listen and the HTTP handlers are set up.
	ready := make(chan string, 1)
	go func() {
		defer close(ready)
		// Copy from the pipe to stderr, keeping an eye out for the "Gopls MCP
		// server: listening on <addr>" string.
		scan := bufio.NewScanner(stderr)
		for scan.Scan() {
			line := scan.Text()
			if _, after, ok := strings.Cut(line, "Gopls MCP server: listening on "); ok {
				ready <- strings.TrimSpace(after)
			}
			fmt.Fprintln(os.Stderr, line)
		}
		if err := scan.Err(); err != nil {
			t.Logf("reading from pipe: %v", err)
		}
	}()

	var addr string
	select {
	case addr = <-ready:
		if addr == "" {
			t.Fatalf("gopls mcp server exited without starting")
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("timed out waiting for gopls mcp server to start")
	}

	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "v0.0.1"}, nil)
	ctx := t.Context()
	mcpSession, err := client.Connect(ctx, &mcp.SSEClientTransport{Endpoint: "http://" + addr}, nil)
	if err != nil {
		t.Fatalf("connecting to server: %v", err)
	}
	defer func() {
		if err := mcpSession.Close(); err != nil {
			// TODO(mkalil): Logf instead of Errof is a workaround for a
			// potential mcp shutdown race:
			// https://github.com/modelcontextprotocol/go-sdk/issues/855
			t.Logf("closing MCP connection: %v", err)
		}
	}()

	var (
		tool = "go_file_context"
		args = map[string]any{"file": filepath.Join(tree, "a.go")}
	)
	res, err := mcpSession.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	got := resultText(t, res)
	want := "example.com"
	if !strings.Contains(got, want) {
		t.Errorf("CallTool(%s, %v) = %+v, want containing %q", tool, args, got, want)
	}
}

func TestMCPVulncheckCommand(t *testing.T) {
	testenv.NeedsTool(t, "go")
	const proxyData = `
-- example.com/vulnmod@v1.0.0/go.mod --
module example.com/vulnmod
go 1.18
-- example.com/vulnmod@v1.0.0/vuln.go --
package vulnmod

// VulnFunc is a vulnerable function.
func VulnFunc() {}
`
	const vulnData = `
-- GO-TEST-0001.yaml --
modules:
  - module: example.com/vulnmod
    versions:
      - introduced: "1.0.0"
    packages:
      - package: example.com/vulnmod
        symbols:
          - VulnFunc
`
	proxyArchive := txtar.Parse([]byte(proxyData))
	proxyFiles := make(map[string][]byte)
	for _, f := range proxyArchive.Files {
		proxyFiles[f.Name] = f.Data
	}
	goproxy, err := fake.WriteProxy(t.TempDir(), proxyFiles)
	if err != nil {
		t.Fatal(err)
	}

	db, err := vulntest.NewDatabase(context.Background(), []byte(vulnData))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Clean()

	tree := writeTree(t, `
-- go.mod --
module example.com/user
go 1.18
require example.com/vulnmod v1.0.0
-- main.go --
package main
import "example.com/vulnmod"
func main() {
	vulnmod.VulnFunc()
}
`)

	// Update go.sum before running gopls, to avoid load failures.
	tidyCmd := exec.CommandContext(t.Context(), "go", "mod", "tidy")
	tidyCmd.Dir = tree
	tidyCmd.Env = append(os.Environ(), "GOPROXY="+goproxy, "GOSUMDB=off")
	if output, err := tidyCmd.CombinedOutput(); err != nil {
		t.Fatalf("go mod tidy failed: %v\n%s", err, output)
	}

	goplsCmd := exec.Command(os.Args[0], "mcp")
	goplsCmd.Env = append(os.Environ(),
		"ENTRYPOINT=goplsMain",
		"GOPROXY="+goproxy,
		"GOSUMDB=off",
		"GOVULNDB="+db.URI(),
	)
	goplsCmd.Dir = tree
	goplsCmd.Stderr = t.Output() // to debug https://go.dev/issue/77334

	ctx := t.Context()
	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "v0.0.1"}, nil)
	mcpSession, err := client.Connect(ctx, &mcp.CommandTransport{Command: goplsCmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := mcpSession.Close(); err != nil {
			// TODO(mkalil): Logf instead of Errof is a workaround for a
			// potential mcp shutdown race:
			// https://github.com/modelcontextprotocol/go-sdk/issues/855
			t.Logf("closing MCP connection: %v", err)
		}
	}()

	res, err := mcpSession.CallTool(ctx, &mcp.CallToolParams{Name: "go_vulncheck", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	jsonBytes, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}

	var result goplsmcp.VulncheckResultOutput
	if err := json.Unmarshal(jsonBytes, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Findings) != 1 {
		t.Errorf("expected 1 finding, got %d", len(result.Findings))
	} else {
		finding := result.Findings[0]
		if finding.ID != "GO-TEST-0001" {
			t.Errorf("expected ID 'GO-TEST-0001', got %q", finding.ID)
		}
		expectedPackages := []string{"Go standard library", "example.com/vulnmod"}
		if !slices.Equal(finding.AffectedPackages, expectedPackages) {
			t.Errorf("expected affected packages %v, got %v", expectedPackages, finding.AffectedPackages)
		}
	}

	if result.Logs == "" {
		t.Errorf("expected logs to be non-empty")
	} else {
		t.Logf("Logs:\n%s", result.Logs)
	}
}

// resultText concatenates the textual content of the given result, reporting
// an error if any content values are non-textual.
func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()

	var buf bytes.Buffer
	for _, content := range res.Content {
		if c, ok := content.(*mcp.TextContent); ok {
			fmt.Fprintf(&buf, "%s\n", c.Text)
		} else {
			t.Errorf("Not text content: %T", content)
		}
	}
	return buf.String()
}
