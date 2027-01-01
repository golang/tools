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
	"runtime"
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
	if !supportsFsnotify(runtime.GOOS) {
		// See golang/go#74580
		t.Skipf("skipping on %s; fsnotify is not supported", runtime.GOOS)
	}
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

func TestMCPCommandOtherDir(t *testing.T) {
	// Test that a headless MCP server analyzes a file in its own module even
	// if the server was started outside that module (golang/go#84388).
	if !supportsFsnotify(runtime.GOOS) {
		// See golang/go#74580
		t.Skipf("skipping on %s; fsnotify is not supported", runtime.GOOS)
	}
	testenv.NeedsExec(t) // stdio transport uses execve(2)
	tree := writeTree(t, `
-- m/go.mod --
module example.com
go 1.18

-- m/a/a.go --
package a

func F() {}

-- m/b/b.go --
package b

import "example.com/a"

func _() { a.F() }
`)

	goplsCmd := exec.Command(os.Args[0], "mcp")
	goplsCmd.Env = append(os.Environ(), "ENTRYPOINT=goplsMain")
	goplsCmd.Dir = tree // not in a module
	goplsCmd.Stderr = t.Output()

	ctx := t.Context()
	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "v0.0.1"}, nil)
	mcpSession, err := client.Connect(ctx, &mcp.CommandTransport{Command: goplsCmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer mcpSession.Close()

	for _, test := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"go_symbol_references", map[string]any{"file": filepath.Join(tree, "m", "a", "a.go"), "symbol": "F"}, "b.go"},
		{"go_diagnostics", map[string]any{"files": []string{filepath.Join(tree, "m", "b", "b.go")}}, "No diagnostics"},
	} {
		res, err := mcpSession.CallTool(ctx, &mcp.CallToolParams{Name: test.tool, Arguments: test.args})
		if err != nil {
			t.Fatal(err)
		}
		if got := resultText(t, res); !strings.Contains(got, test.want) {
			t.Errorf("CallTool(%s, %v) = %q, want containing %q", test.tool, test.args, got, test.want)
		}
	}
}

func TestMCPCommandExcludedModule(t *testing.T) {
	// Test that a tool call for a file in a module that is excluded from the
	// enclosing go.work file doesn't load the same workspace again, but that a
	// module with a closer go.work file is still loaded.
	if !supportsFsnotify(runtime.GOOS) {
		// See golang/go#74580
		t.Skipf("skipping on %s; fsnotify is not supported", runtime.GOOS)
	}
	testenv.NeedsExec(t) // stdio transport uses execve(2)
	tree := writeTree(t, `
-- go.work --
go 1.18
use ./in

-- in/go.mod --
module example.com/in
go 1.18

-- in/in.go --
package in

-- out/go.mod --
module example.com/out
go 1.18

-- out/out.go --
package out

-- nested/go.work --
go 1.18
use ./m

-- nested/m/go.mod --
module example.com/m
go 1.18

-- nested/m/m.go --
package m
`)

	for _, test := range []struct {
		name          string
		gowork        string // value of GOWORK
		wantAfterOut  int    // number of workspaces after a call for out.go
		wantAfterNest int    // number of workspaces after another call for m.go
	}{
		{"nearest", "", 1, 2},
		{"explicit", filepath.Join(tree, "go.work"), 1, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			goplsCmd := exec.Command(os.Args[0], "mcp")
			goplsCmd.Env = append(os.Environ(), "ENTRYPOINT=goplsMain", "GOWORK="+test.gowork)
			goplsCmd.Dir = tree
			goplsCmd.Stderr = t.Output()

			ctx := t.Context()
			client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "v0.0.1"}, nil)
			mcpSession, err := client.Connect(ctx, &mcp.CommandTransport{Command: goplsCmd}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer mcpSession.Close()

			call := func(tool string, args map[string]any) string {
				t.Helper()
				res, err := mcpSession.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
				if err != nil {
					t.Fatal(err)
				}
				if res.IsError {
					t.Fatalf("CallTool(%s, %v) failed: %s", tool, args, resultText(t, res))
				}
				return resultText(t, res)
			}
			check := func(file string, want int) {
				t.Helper()
				call("go_diagnostics", map[string]any{"files": []string{file}})
				summary := call("go_workspace", map[string]any{})
				if got := strings.Count(summary, "go workspace defined by"); got != want {
					t.Errorf("after go_diagnostics(%s), got %d workspaces, want %d:\n%s", file, got, want, summary)
				}
			}
			check(filepath.Join(tree, "out", "out.go"), test.wantAfterOut)
			check(filepath.Join(tree, "nested", "m", "m.go"), test.wantAfterNest)
		})
	}
}

func TestMCPCommandLogging(t *testing.T) {
	// Test that logging flags for headless MCP subcommand work as intended.
	if !supportsFsnotify(runtime.GOOS) {
		// See golang/go#74580
		t.Skipf("skipping on %s; fsnotify is not supported", runtime.GOOS)
	}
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
	if !supportsFsnotify(runtime.GOOS) {
		// See golang/go#74580
		t.Skipf("skipping on %s; fsnotify is not supported", runtime.GOOS)
	}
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
	if !supportsFsnotify(runtime.GOOS) {
		// See golang/go#74580
		t.Skipf("skipping on %s; fsnotify is not supported", runtime.GOOS)
	}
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

// supportsFsnotify returns true if fsnotify supports the os.
func supportsFsnotify(os string) bool {
	return os == "darwin" || os == "linux" || os == "windows"
}
