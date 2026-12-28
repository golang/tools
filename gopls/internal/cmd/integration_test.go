// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package cmdtest contains the test suite for the command line behavior of gopls.
package cmd_test

// This file defines integration tests of each gopls subcommand that
// fork+exec the command in a separate process.
//
// (Rather than execute 'go build gopls' during the test, we reproduce
// the main entrypoint in the test executable.)
//
// The purpose of this test is to exercise client-side logic such as
// argument parsing and formatting of LSP RPC responses, not server
// behavior; see lsp_test for that.
//
// All tests run in parallel.
//
// TODO(adonovan):
// - Use markers to represent positions in the input and in assertions.
// - Coverage of cross-cutting things like cwd, environ, span parsing, etc.
// - Subcommands that accept -write and -diff flags implement them
//   consistently; factor their tests.
// - Add missing test for 'vulncheck' subcommand.
// - Add tests for client-only commands: serve, help, api-json, licenses.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/tools/gopls/internal/cmd"
	"golang.org/x/tools/gopls/internal/debug"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/util/bug"
	"golang.org/x/tools/gopls/internal/version"
	"golang.org/x/tools/internal/testenv"
	"golang.org/x/tools/txtar"
)

// TestVersion tests the 'version' subcommand (info.go).
func TestVersion(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, "")

	// There's not much we can robustly assert about the actual version.
	want := version.Version() // e.g. "master"

	// basic
	{
		res := gopls(t, tree, "version")
		res.checkExit(true)
		res.checkStdout(want)
	}

	// basic, with version override
	{
		res := goplsWithEnv(t, tree, []string{"TEST_GOPLS_VERSION=v1.2.3"}, "version")
		res.checkExit(true)
		res.checkStdout(`v1\.2\.3`)
	}

	// -json flag
	{
		res := gopls(t, tree, "version", "-json")
		res.checkExit(true)
		var v debug.ServerVersion
		if res.toJSON(&v) {
			if v.Version != want {
				t.Errorf("expected Version %q, got %q (%v)", want, v.Version, res)
			}
		}
	}
}

func TestProfileFlags(t *testing.T) {
	t.Parallel()
	tree := writeTree(t, "")
	cpuProfile := filepath.Join(t.TempDir(), "cpu.prof")
	res := gopls(t, tree, "-profile.cpu="+cpuProfile, "version")
	res.checkExit(true)
	if info, err := os.Stat(cpuProfile); err != nil || info.Size() == 0 {
		t.Errorf("expected non-empty profile file %s, got err=%v", cpuProfile, err)
	}
}

func TestSubcommandTelemetry(t *testing.T) {
	t.Parallel()
	tree := writeTree(t, "")

	for _, tc := range []struct {
		args []string
		want string // empty expects no gopls/subcommand: counter
	}{
		{[]string{"version"}, "gopls/subcommand:version"},
		// Argument validation happens inside Run, so missing-arg errors still count.
		{[]string{"definition"}, "gopls/subcommand:definition"},
		{[]string{"inspect"}, "gopls/subcommand:inspect"},
		{[]string{"references"}, "gopls/subcommand:references"},
		{[]string{"lsp"}, ""},
		{[]string{"lsp", "-input=-", "extra"}, "gopls/subcommand:lsp-input"},
		{[]string{"remote", "debug", "a", "b"}, "gopls/subcommand:remote-debug"},
		{[]string{"nosuchcmd"}, ""},
		{[]string{"remote", "nosuchsubcmd"}, ""},
		{[]string{"version", "-h"}, ""},
		{[]string{"version", "-nosuchflag"}, ""},
		{[]string{"serve", "extra"}, ""},
	} {
		t.Run(strings.Join(tc.args, "_"), func(t *testing.T) {
			t.Parallel()
			res := goplsWithEnv(t, tree, []string{"GODEBUG=countertrace=1"}, tc.args...)
			var got []string
			for line := range strings.Lines(res.stderr) {
				if name, ok := strings.CutPrefix(line, `counter: Add "`); ok {
					if name, ok := strings.CutSuffix(name, "\" += 1\n"); ok && strings.HasPrefix(name, "gopls/subcommand:") {
						got = append(got, name)
					}
				}
			}
			var want []string
			if tc.want != "" {
				want = []string{tc.want}
			}
			if !slices.Equal(got, want) {
				t.Errorf("subcommand counters = %v, want %v\nstderr:\n%s", got, want, res.stderr)
			}
		})
	}
}

// TestCheck tests the 'check' subcommand (check.go).
func TestCheck(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a.go --
package a
import "fmt"
var _ = fmt.Sprintf("%s", 123)

-- b.go --
package a
import "fmt"
var _ = fmt.Sprintf("%d", "123")
-- c/c.go --
package c
var C int
-- c/c2.go --
package c
var C int
-- d/d.go --
package d

import "io/ioutil"

var _ = ioutil.ReadFile
`)

	// no files
	{
		res := gopls(t, tree, "check")
		res.checkExit(true)
		if res.stdout != "" {
			t.Errorf("unexpected output: %v", res)
		}
	}

	// one file
	{
		res := gopls(t, tree, "check", "./a.go")
		res.checkExit(true)
		res.checkStdout("fmt.Sprintf format %s has arg 123 of wrong type int")
	}

	// two files
	{
		res := gopls(t, tree, "check", "./a.go", "./b.go")
		res.checkExit(true)
		res.checkStdout(`a.go:.* fmt.Sprintf format %s has arg 123 of wrong type int`)
		res.checkStdout(`b.go:.* fmt.Sprintf format %d has arg "123" of wrong type string`)
	}

	// diagnostic with related information spanning files
	{
		res := gopls(t, tree, "check", "./c/c2.go")
		res.checkExit(true)
		res.checkStdout(`c2.go:2:5-6: C redeclared in this block`)
		res.checkStdout(`c.go:2:5-6: - other declaration of C`)
	}

	// No deprecated (hint) diagnostic without -severity.
	{
		res := gopls(t, tree, "check", "./d/d.go")
		res.checkExit(true)
		if len(res.stdout) > 0 {
			t.Errorf("check ./d/d.go returned unexpected output:\n%s", res.stdout)
		}
	}

	// Deprecated (hint) diagnostics with -severity=hint
	{
		res := gopls(t, tree, "check", "-severity=hint", "./d/d.go")
		res.checkExit(true)
		res.checkStdout(`ioutil.ReadFile is deprecated`)
	}
}

// TestCallHierarchy tests the 'call_hierarchy' subcommand (call_hierarchy.go).
func TestCallHierarchy(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a.go --
package a
func f() {}
func g() {
	f()
}
func h() {
	f()
	f()
}
`)
	// missing position
	{
		res := gopls(t, tree, "call_hierarchy")
		res.checkExit(false)
		res.checkStderr("expects 1 argument")
	}
	// wrong place
	{
		res := gopls(t, tree, "call_hierarchy", "a.go:1")
		res.checkExit(false)
		res.checkStderr("identifier not found")
	}
	// f is called once from g and twice from h.
	{
		res := gopls(t, tree, "call_hierarchy", "a.go:2:6")
		res.checkExit(true)
		// We use regexp '.' as an OS-agnostic path separator.
		res.checkStdout("ranges 7:2-3, 8:2-3 in ..a.go from/to function h in ..a.go:6:6-7")
		res.checkStdout("ranges 4:2-3 in ..a.go from/to function g in ..a.go:3:6-7")
		res.checkStdout("identifier: function f in ..a.go:2:6-7")
	}
}

// TestCodeLens tests the 'codelens' subcommand (codelens.go).
func TestCodeLens(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a/a.go --
package a
-- a/a_test.go --
package a_test
import "testing"
func TestPass(t *testing.T) {}
func TestFail(t *testing.T) { t.Fatal("fail") }
`)
	// missing position
	{
		res := gopls(t, tree, "codelens")
		res.checkExit(false)
		res.checkStderr("requires a file name")
	}
	// list code lenses
	{
		res := gopls(t, tree, "codelens", "./a/a_test.go")
		res.checkExit(true)
		res.checkStdout(`a_test.go:3: "run test" \[gopls.run_tests\]`)
		res.checkStdout(`a_test.go:4: "run test" \[gopls.run_tests\]`)
	}
	// no codelens with title/position
	{
		res := gopls(t, tree, "codelens", "-exec", "./a/a_test.go:1", "nope")
		res.checkExit(false)
		res.checkStderr(`no code lens at .* with title "nope"`)
	}
	// run the passing test
	{
		res := gopls(t, tree, "-v", "codelens", "-exec", "./a/a_test.go:3", "run test")
		res.checkExit(true)
		res.checkStderr(`PASS: TestPass`)         // from go test
		res.checkStderr("Info: all tests passed") // from gopls.test
	}
	// run the failing test
	{
		res := gopls(t, tree, "codelens", "-exec", "./a/a_test.go:4", "run test")
		res.checkExit(false)
		res.checkStderr(`FAIL	example.com/a`)
		res.checkStderr("Info: 1 / 1 tests failed")
	}
}

// TestDefinition tests the 'definition' subcommand (definition.go).
func TestDefinition(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a.go --
package a
import "fmt"
func f() {
	fmt.Println()
}
func g() {
	f()
}
`)
	// missing position
	{
		res := gopls(t, tree, "definition")
		res.checkExit(false)
		res.checkStderr("expects 1 argument")
	}
	// intra-package
	{
		res := gopls(t, tree, "definition", "a.go:7:2") // "f()"
		res.checkExit(true)
		res.checkStdout("a.go:3:6-7: defined here as func f")
	}
	// cross-package
	{
		res := gopls(t, tree, "definition", "a.go:4:7") // "Println"
		res.checkExit(true)
		res.checkStdout("print.go.* defined here as func fmt.Println")
		res.checkStdout("Println formats using the default formats for its operands")
	}
	// -json and -markdown
	{
		res := gopls(t, tree, "definition", "-json", "-markdown", "a.go:4:7")
		res.checkExit(true)
		var defn cmd.DefinitionJSON
		if res.toJSON(&defn) {
			if !strings.HasPrefix(defn.Description, "```go\nfunc fmt.Println") {
				t.Errorf("Description does not start with markdown code block. Got: %s", defn.Description)
			}
		}
	}
}

// TestExecute tests the 'execute' subcommand (execute.go).
func TestExecute(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- hello.go --
package a
func main() {}

-- hello_test.go --
package a
import "testing"
func TestHello(t *testing.T) {
	t.Fatal("oops")
}
`)
	// missing command name
	{
		res := gopls(t, tree, "execute")
		res.checkExit(false)
		res.checkStderr("requires a command")
	}
	// bad command
	{
		res := gopls(t, tree, "execute", "gopls.foo")
		res.checkExit(false)
		res.checkStderr("unrecognized command: gopls.foo")
	}
	// too few arguments
	{
		res := gopls(t, tree, "execute", "gopls.run_tests")
		res.checkExit(false)
		res.checkStderr("expected 1 input arguments, got 0")
	}
	// too many arguments
	{
		res := gopls(t, tree, "execute", "gopls.run_tests", "null", "null")
		res.checkExit(false)
		res.checkStderr("expected 1 input arguments, got 2")
	}
	// argument is not JSON
	{
		res := gopls(t, tree, "execute", "gopls.run_tests", "hello")
		res.checkExit(false)
		res.checkStderr("argument 1 is not valid JSON: invalid character 'h'")
	}
	// add import, show diff
	hello := "file://" + filepath.ToSlash(tree) + "/hello.go"
	{
		res := gopls(t, tree, "execute", "-d", "gopls.add_import", `{"ImportPath": "fmt", "URI": "`+hello+`"}`)
		res.checkExit(true)
		res.checkStdout(`[+]import "fmt"`)
	}
	// list known packages (has a result)
	{
		res := gopls(t, tree, "execute", "gopls.list_known_packages", `{"URI": "`+hello+`"}`)
		res.checkExit(true)
		res.checkStdout(`"fmt"`)
		res.checkStdout(`"encoding/json"`)
	}
	// run tests
	{
		helloTest := "file://" + filepath.ToSlash(tree) + "/hello_test.go"
		res := gopls(t, tree, "execute", "gopls.run_tests", `{"URI": "`+helloTest+`", "Tests": ["TestHello"]}`)
		res.checkExit(false)
		res.checkStderr(`hello_test.go:4: oops`)
		res.checkStderr(`1 / 1 tests failed`)
	}
}

// TestFoldingRanges tests the 'folding_ranges' subcommand (folding_range.go).
func TestFoldingRanges(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a.go --
package a
func f(x int) {
	// hello
}
`)
	// missing filename
	{
		res := gopls(t, tree, "folding_ranges")
		res.checkExit(false)
		res.checkStderr("expects 1 argument")
	}
	// success
	{
		res := gopls(t, tree, "folding_ranges", "a.go")
		res.checkExit(true)
		res.checkStdout("2:8-2:13") // params (x int)
		res.checkStdout("2:16-4:1") //   body { ... }
	}
}

// TestFormat tests the 'format' subcommand (format.go).
func TestFormat(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- a.go --
package a ;  func f ( ) { }
`)
	const want = `package a

func f() {}
`

	// no files => nop
	{
		res := gopls(t, tree, "format")
		res.checkExit(true)
	}
	// default => print formatted result
	{
		res := gopls(t, tree, "format", "a.go")
		res.checkExit(true)
		if res.stdout != want {
			t.Errorf("format: got <<%s>>, want <<%s>>", res.stdout, want)
		}
	}
	// start/end position not supported (unless equal to start/end of file)
	{
		res := gopls(t, tree, "format", "a.go:1-2")
		res.checkExit(false)
		res.checkStderr("only full file formatting supported")
	}
	// -list: show only file names
	{
		res := gopls(t, tree, "format", "-list", "a.go")
		res.checkExit(true)
		res.checkStdout("a.go")
	}
	// -diff prints a unified diff
	{
		res := gopls(t, tree, "format", "-diff", "a.go")
		res.checkExit(true)
		// We omit the filenames as they vary by OS.
		want := `
-package a ;  func f ( ) { }
+package a
+
+func f() {}
`
		res.checkStdout(regexp.QuoteMeta(want))
	}
	// -write updates the file
	{
		res := gopls(t, tree, "format", "-write", "a.go")
		res.checkExit(true)
		res.checkStdout("^$") // empty
		checkContent(t, filepath.Join(tree, "a.go"), want)
	}
}

// TestHighlight tests the 'highlight' subcommand (highlight.go).
func TestHighlight(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- a.go --
package a
import "fmt"
func f() {
	fmt.Println()
	fmt.Println()
}
`)

	// no arguments
	{
		res := gopls(t, tree, "highlight")
		res.checkExit(false)
		res.checkStderr("expects 1 argument")
	}
	// all occurrences of Println
	{
		res := gopls(t, tree, "highlight", "a.go:4:7")
		res.checkExit(true)
		res.checkStdout("a.go:4:6-13")
		res.checkStdout("a.go:5:6-13")
	}
}

// TestImplementations tests the 'implementation' subcommand (implementation.go).
func TestImplementations(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a/a.go --
package a

type I interface {
	M()
}

type T int

func (T) M() {}

func (T) String() string { return "" }

-- a/stringer.go --
package a

import "fmt"

var _ fmt.Stringer = T(0)

type N struct{}

-- b/b.go --
package b

type U struct{}

func (*U) M() {}
`)

	// no arguments
	{
		res := gopls(t, tree, "implementation")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta("implementation expects 1 argument (target), or 0 arguments with -pos"))
	}
	// resolve target error
	{
		res := gopls(t, tree, "implementation", "example.com/c.I")
		res.checkExit(false)
		res.checkStderr("package not found: example.com/c")
	}
	// interface type: concrete implementations, ordered by location
	{
		res := gopls(t, tree, "implementation", "example.com/a.I")
		res.checkExit(true)
		res.checkStdoutExactLinesContain(`a.go:7:6-7`, `b.go:3:6-7`)
	}
	// interface method
	{
		res := gopls(t, tree, "implementation", "example.com/a.I.M")
		res.checkExit(true)
		res.checkStdoutExactLinesContain(`a.go:9:10-11`, `b.go:5:11-12`)
	}
	// relative target query and -pkg flag
	{
		res := gopls(t, tree, "implementation", "-pkg=example.com/a", "I")
		res.checkExit(true)
		res.checkStdoutExactLinesContain("a.go:7:6-7", "b.go:3:6-7")
	}
	// -pos without a target
	{
		res := gopls(t, tree, "implementation", "-pos=a/a.go:3:6")
		res.checkExit(true)
		res.checkStdoutExactLinesContain("a.go:7:6-7", "b.go:3:6-7")
	}
	// concrete method: abstract methods it implements (including std lib)
	{
		res := gopls(t, tree, "implementation", "example.com/a.T.String")
		res.checkExit(true)
		// We use regexp '.' as an OS-agnostic path separator.
		res.checkStdout("fmt.print.go:")     // fmt.Stringer.String
		res.checkStdout("runtime.error.go:") // runtime.stringer.String
	}
	// no results: type with no methods
	{
		res := gopls(t, tree, "implementation", "example.com/a.N")
		res.checkExit(true)
		res.checkStdoutExactLinesContain("no implementations found")
	}
	// no results with -json: empty list
	{
		res := gopls(t, tree, "implementation", "-json", "example.com/a.N")
		res.checkExit(true)
		res.checkStdoutOmits("no implementations")
		var got cmd.ImplementationsJSON
		if res.toJSON(&got) && got.Implementations == nil {
			t.Errorf("got nil implementations, want empty list: %s", res.stdout)
		}
		res.checkStdout(`"implementations": \[\]`)
	}
	// -limit caps results ordered by location
	{
		res := gopls(t, tree, "implementation", "-limit=1", "example.com/a.I")
		res.checkExit(true)
		res.checkStdoutExactLinesContain(`a.go:7:6-7`,
			regexp.QuoteMeta("(showing 1 of 2 implementations)"))
	}
	// -limit that doesn't truncate prints no summary
	{
		res := gopls(t, tree, "implementation", "-limit=2", "example.com/a.I")
		res.checkExit(true)
		res.checkStdoutExactLinesContain(`a.go:7:6-7`, `b.go:3:6-7`)
	}
	// -limit with -json reports total
	{
		res := gopls(t, tree, "implementation", "-json", "-limit=1", "example.com/a.I")
		res.checkExit(true)
		var got cmd.ImplementationsJSON
		if res.toJSON(&got) {
			if len(got.Implementations) != 1 || got.Total != 2 {
				t.Errorf("got %d implementations, total %d; want 1, 2: %s",
					len(got.Implementations), got.Total, res.stdout)
			}
		}
	}
	// -context prints the declaration line of each result
	{
		res := gopls(t, tree, "implementation", "-context=1", "example.com/a.I.M")
		res.checkExit(true)
		res.checkStdoutExactLinesContain(
			`a.go:9:10-11`, regexp.QuoteMeta("\t9: func (T) M() {}"), ``,
			`b.go:5:11-12`, regexp.QuoteMeta("\t5: func (*U) M() {}"), ``)
	}
	// -context with -json
	{
		res := gopls(t, tree, "implementation", "-json", "-context=1", "-limit=1", "example.com/a.I")
		res.checkExit(true)
		var got cmd.ImplementationsJSON
		if res.toJSON(&got) {
			if len(got.Implementations) != 1 || got.Implementations[0].Context != "type T int" {
				t.Errorf("unexpected implementations: %+v", got.Implementations)
			}
		}
	}
	// -json
	{
		res := gopls(t, tree, "implementation", "-json", "example.com/a.I")
		res.checkExit(true)
		var got cmd.ImplementationsJSON
		if res.toJSON(&got) {
			if len(got.Implementations) != 2 || got.Total != 2 {
				t.Fatalf("got %d implementations, total %d; want 2, 2: %+v",
					len(got.Implementations), got.Total, got)
			}
			for i, want := range []string{"a.go:7:6-7", "b.go:3:6-7"} {
				if s := fmt.Sprint(got.Implementations[i].Location); !strings.HasSuffix(filepath.ToSlash(s), want) {
					t.Errorf("implementation %d: got location %s, want suffix %s", i, s, want)
				}
			}
		}
	}
}

// TestImports tests the 'imports' subcommand (imports.go).
func TestImports(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- a.go --
package a
func _() {
	fmt.Println()
}
-- b.go --
package a
func f() {
	strings.Contains("a", "b")
}
-- c.go --
package a
func g() {}
`)

	wantA := `
package a

import "fmt"
func _() {
	fmt.Println()
}
`[1:]

	wantB := `
package a

import "strings"
func f() {
	strings.Contains("a", "b")
}
`[1:]

	// no files => nop
	{
		res := gopls(t, tree, "imports")
		res.checkExit(true)
		res.checkStdout("^$")
	}
	// default: print with imports
	{
		res := gopls(t, tree, "imports", "a.go")
		res.checkExit(true)
		if res.stdout != wantA {
			t.Errorf("imports: got <<%s>>, want <<%s>>", res.stdout, wantA)
		}
	}
	// -list: show only names of edited files
	{
		res := gopls(t, tree, "imports", "-list", "a.go", "b.go", "c.go")
		res.checkExit(true)
		res.checkStdout("a.go")
		res.checkStdout("b.go")
		if strings.Contains(res.stdout, "c.go") {
			t.Errorf("imports -list: unexpectedly listed unchanged c.go: %s", res.stdout)
		}
	}
	// -diff: show unified diffs for multiple files
	{
		res := gopls(t, tree, "imports", "-diff", "a.go", "b.go", "c.go")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta(`+import "fmt"`))
		res.checkStdout(regexp.QuoteMeta(`+import "strings"`))
	}
	// -write: update multiple files in place
	{
		res := gopls(t, tree, "imports", "-write", "a.go", "b.go", "c.go")
		res.checkExit(true)
		res.checkStdout("^$")
		checkContent(t, filepath.Join(tree, "a.go"), wantA)
		checkContent(t, filepath.Join(tree, "b.go"), wantB)
	}
}

// TestLinks tests the 'links' subcommand (links.go).
func TestLinks(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- a.go --
// Link in package doc: https://pkg.go.dev/
package a

// Link in internal comment: https://go.dev/cl

// Doc comment link: https://blog.go.dev/
func f() {}
`)
	// no arguments
	{
		res := gopls(t, tree, "links")
		res.checkExit(false)
		res.checkStderr("expects 1 argument")
	}
	// success
	{
		res := gopls(t, tree, "links", "a.go")
		res.checkExit(true)
		res.checkStdout("https://go.dev/cl")
		res.checkStdout("https://pkg.go.dev")
		res.checkStdout("https://blog.go.dev/")
	}
	// -json
	{
		res := gopls(t, tree, "links", "-json", "a.go")
		res.checkExit(true)
		res.checkStdout("https://pkg.go.dev")
		res.checkStdout("https://go.dev/cl")
		res.checkStdout("https://blog.go.dev/") // at 5:21-5:41
		var links []protocol.DocumentLink
		if res.toJSON(&links) {
			// Check just one of the three locations.
			if got, want := fmt.Sprint(links[2].Range), "5:21-5:41"; got != want {
				t.Errorf("wrong link location: got %v, want %v", got, want)
			}
		}
	}
}

// TestReferences tests the 'references' subcommand (references.go).
func TestReferences(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a/a.go --
package a

import "fmt"

func Foo() {}

func f() {
	fmt.Println()
	Foo()
}

-- b/b.go --
package b

import (
	"fmt"
	"example.com/a"
)

func g() {
	fmt.Println()
	a.Foo()
}
`)
	// no arguments
	{
		res := gopls(t, tree, "references")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta(`references expects 1 argument (target)`))
	}
	// fmt.Println
	{
		res := gopls(t, tree, "references", "fmt.Println")
		res.checkExit(true)
		res.checkStdout("a.go:8:6-13", "b.go:9:6-13")
	}
	// resolve target error
	{
		res := gopls(t, tree, "references", "example.com/c.Foo")
		res.checkExit(false)
		res.checkStderr("package not found: example.com/c")
	}
	// basic target query (without declaration)
	{
		res := gopls(t, tree, "references", "example.com/a.Foo")
		res.checkExit(true)
		res.checkStdout(`a.go:9:2-5`, `b.go:10:4-7`)
	}
	// relative target query and -pkg flag
	{
		res := gopls(t, tree, "references", "-pkg=example.com/a", "Foo")
		res.checkExit(true)
		res.checkStdout("a.go:9:2-5", "b.go:10:4-7")
	}
	// rel target query without pkg fails, validation for the two tests below
	{
		res := gopls(t, tree, "references", "Foo")
		res.checkExit(false)
		res.checkStderr("no package metadata for directory")
	}
	// relative target query
	{
		res := gopls(t, tree, "references", "a.Foo")
		res.checkExit(true)
		res.checkStdout("a.go:9:2-5", "b.go:10:4-7")
	}
	// -pos target query (with just providing the definition file of the target)
	{
		res := gopls(t, tree, "references", "-pos=a/a.go", "Foo")
		res.checkExit(true)
		res.checkStdout("a.go:9:2-5", "b.go:10:4-7")
	}
	// -pos without a positional target (at definition and call site)
	{
		res := gopls(t, tree, "references", "-pos=a/a.go:5:6")
		res.checkExit(true)
		res.checkStdoutExactLinesContain("a.go:9:2-5", "b.go:10:4-7")

		res = gopls(t, tree, "references", "-declaration", "-pos=b/b.go:10:4")
		res.checkExit(true)
		res.checkStdoutExactLinesContain("a.go:5:6-9", "a.go:9:2-5", "b.go:10:4-7")
	}
	// -pos flag/argument conflict errors
	{
		res := gopls(t, tree, "references", "-pkg=example.com/a", "-pos=a/a.go:5:6")
		res.checkExit(false)
		res.checkStderr("cannot use -pkg with -pos")

		res = gopls(t, tree, "references", "-pkg=example.com/a", "-pos=a/a.go", "Foo")
		res.checkExit(false)
		res.checkStderr("cannot use -pkg with -pos")

		res = gopls(t, tree, "references", "-pos=a/a.go:5:6", "Foo", "Bar")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta("references with -pos expects 0 or 1 argument (target)"))
	}
	// -declaration flag includes declaration at a.go:5:6-9
	{
		res := gopls(t, tree, "references", "-declaration", "example.com/a.Foo")
		res.checkExit(true)
		res.checkStdoutExactLinesContain("a.go:5:6-9", "a.go:9:2-5", "b.go:10:4-7")
	}
	// -limit flag caps results ordered by location
	{
		res := gopls(t, tree, "references", "-declaration", "-limit=2", "example.com/a.Foo")
		res.checkExit(true)
		// make sure there are exactly two results in line sorted order.
		res.checkStdoutExactLinesContain(`a.go:5:6-9`, `a.go:9:2-5`)
	}
	// -context=1 prints only the reference line itself
	{
		res := gopls(t, tree, "references", "-context=1", "-limit=1", "example.com/a.Foo")
		res.checkExit(true)
		res.checkStdoutExactLinesContain(
			"a.go:9:2-5",
			regexp.QuoteMeta("\t9: \tFoo()"),
			"", // -context adds an empty line at the end of each ref
		)
	}
	// -context=2 prints 1 line before and 1 line after the reference line
	{
		res := gopls(t, tree, "references", "-context=2", "-limit=1", "example.com/a.Foo")
		res.checkExit(true)
		res.checkStdoutExactLinesContain(
			"a.go:9:2-5",
			regexp.QuoteMeta("\t8: \tfmt.Println()"),
			regexp.QuoteMeta("\t9: \tFoo()"),
			regexp.QuoteMeta("\t10: }"),
			"", // -context adds an empty line at the end of each ref
		)
	}
	// -json flag without -context omits context field
	{
		res := gopls(t, tree, "references", "-json", "example.com/a.Foo")
		res.checkExit(true)
		if strings.Contains(res.stdout, `"context"`) {
			t.Errorf("unexpected context field in JSON output: %s", res.stdout)
		}
		var refs cmd.ReferencesJSON
		if res.toJSON(&refs) {
			if len(refs.References) != 2 {
				t.Fatalf("got %d references, want 2", len(refs.References))
			}
			if loc := fmt.Sprint(refs.References[0].Location); !strings.HasSuffix(filepath.ToSlash(loc), "a/a.go:9:2-5") {
				t.Errorf("References[0].Location = %q, expected suffix a/a.go:9:2-5", loc)
			}
			if loc := fmt.Sprint(refs.References[1].Location); !strings.HasSuffix(filepath.ToSlash(loc), "b/b.go:10:4-7") {
				t.Errorf("References[1].Location = %q, expected suffix b/b.go:10:4-7", loc)
			}
		}
	}
	// -json flag with -context=2 includes surrounding lines without line numbers
	{
		res := gopls(t, tree, "references", "-json", "-context=2", "-limit=1", "example.com/a.Foo")
		res.checkExit(true)
		var refs cmd.ReferencesJSON
		if res.toJSON(&refs) {
			if len(refs.References) != 1 {
				t.Fatalf("got %d references, want 1", len(refs.References))
			}
			if refs.References[0].Context != "\tfmt.Println()\n\tFoo()\n}" {
				t.Errorf("unexpected References[0].Context: %q", refs.References[0].Context)
			}
		}
	}
}

// TestSignature tests the 'signature' subcommand (signature.go).
func TestSignature(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a.go --
package a
import "fmt"
func f() {
	fmt.Println(123)
}
`)
	// no arguments
	{
		res := gopls(t, tree, "signature")
		res.checkExit(false)
		res.checkStderr("expects 1 argument")
	}
	// at 123 inside fmt.Println() call
	{
		res := gopls(t, tree, "signature", "a.go:4:15")
		res.checkExit(true)
		res.checkStdout("Println\\(a ...")
		res.checkStdout("Println formats using the default formats...")
	}
}

// TestPrepareRename tests the 'prepare_rename' subcommand (prepare_rename.go).
func TestPrepareRename(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a.go --
package a
func oldname() {}
`)
	// no arguments
	{
		res := gopls(t, tree, "prepare_rename")
		res.checkExit(false)
		res.checkStderr("expects 1 argument")
	}
	// in 'package' keyword
	{
		res := gopls(t, tree, "prepare_rename", "a.go:1:3")
		res.checkExit(false)
		res.checkStderr("request is not valid at the given position")
	}
	// in 'package' identifier (not supported by client)
	{
		res := gopls(t, tree, "prepare_rename", "a.go:1:9")
		res.checkExit(false)
		res.checkStderr("can't rename package")
	}
	// in func oldname
	{
		res := gopls(t, tree, "prepare_rename", "a.go:2:9")
		res.checkExit(true)
		res.checkStdout("a.go:2:6-13") // all of "oldname"
	}
}

// TestRename tests the 'rename' subcommand (rename.go).
func TestRename(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a.go --
package a
func oldname() {}
`)
	// no arguments
	{
		res := gopls(t, tree, "rename")
		res.checkExit(false)
		res.checkStderr("expects 2 arguments")
	}
	// missing newname
	{
		res := gopls(t, tree, "rename", "a.go:1:3")
		res.checkExit(false)
		res.checkStderr("expects 2 arguments")
	}
	// in 'package' keyword
	{
		res := gopls(t, tree, "rename", "-pos=a.go:1:3", "newname")
		res.checkExit(false)
		res.checkStderr("no identifier found")
	}
	// in 'package' identifier
	{
		res := gopls(t, tree, "rename", "-pos=a.go:1:9", "newname")
		res.checkExit(false)
		res.checkStderr(`cannot rename package: module path .* same as the package path, so .* no effect`)
	}
	// success, func oldname (and -diff) via -pos
	{
		res := gopls(t, tree, "rename", "-diff", "-pos=a.go:2:9", "newname")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("-func oldname() {}"))
		res.checkStdout(regexp.QuoteMeta("+func newname() {}"))
	}
	// default (no write/output flags) emits unified diff instead of whole files
	{
		res := gopls(t, tree, "rename", "-pos=a.go:2:9", "newname")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("-func oldname() {}"))
		res.checkStdout(regexp.QuoteMeta("+func newname() {}"))
		checkContent(t, filepath.Join(tree, "a.go"), "package a\nfunc oldname() {}\n")
	}
	// flag and argument conflict errors
	{
		res := gopls(t, tree, "rename", "-pos=a.go:2:9")
		res.checkExit(false)
		res.checkStderr("expects 1 argument")
	}
	{
		res := gopls(t, tree, "rename", "-pkg=example.com", "-pos=a.go:2:9", "newname")
		res.checkExit(false)
		res.checkStderr("cannot use -pkg with -pos")
	}
	{
		res := gopls(t, tree, "rename", "-pos=a.go", "newname")
		res.checkExit(false)
		res.checkStderr("-pos without a target symbol requires line:col or #offset coordinates")
	}
	{
		res := gopls(t, tree, "rename", "-pos=a.go:2:9-12", "newname")
		res.checkExit(false)
		res.checkStderr("-pos without a target symbol must be a single point, not a range")
	}
	{
		res := gopls(t, tree, "rename", "-pos=a.go:", "newname")
		res.checkExit(false)
		res.checkStderr("missing position after ':'")
	}

	// Symbol-addressed, -pos, and -json rename across packages.
	multi := writeTree(t, `
-- go.mod --
module example.com
go 1.18
-- a/a.go --
package a

func OldFunc() {
	localVar := 1
	_ = localVar
}
-- b/b.go --
package b

import "example.com/a"

func Caller() {
	a.OldFunc()
}
`)
	aFile := filepath.Join(multi, "a", "a.go")
	bFile := filepath.Join(multi, "b", "b.go")
	// Note: gopls() replaces the temp dir prefix in stdout with "." on Unix
	// (while JSON-escaped backslashes on Windows keep the full path).
	editsFor := func(edits map[string][]cmd.TextEditJSON, suffix string) []cmd.TextEditJSON {
		for k, v := range edits {
			if strings.HasSuffix(filepath.ToSlash(k), suffix) {
				return v
			}
		}
		return nil
	}

	// Qualified symbol target with -json dry-run (does not modify disk).
	{
		res := gopls(t, multi, "rename", "-json", "example.com/a.OldFunc", "NewFunc")
		res.checkExit(true)
		for _, omitted := range []string{`"renames"`, `"created"`, `"deleted"`} {
			if strings.Contains(res.stdout, omitted) {
				t.Errorf("unexpected %s field in JSON output: %s", omitted, res.stdout)
			}
		}
		var got cmd.TransformationJSON
		if res.toJSON(&got) {
			if got.Applied {
				t.Errorf("got Applied=true for dry-run, want false")
			}
			if len(got.Edits) != 2 {
				t.Fatalf("got edits for %d files, want 2: %+v", len(got.Edits), got.Edits)
			}
			aEdits := editsFor(got.Edits, "/a/a.go")
			if len(aEdits) != 1 || aEdits[0].NewText != "NewFunc" ||
				aEdits[0].Range.Start.Line() != 3 || aEdits[0].Range.Start.Column() != 6 || aEdits[0].Range.Start.Offset() != 16 ||
				aEdits[0].Range.End.Line() != 3 || aEdits[0].Range.End.Column() != 13 || aEdits[0].Range.End.Offset() != 23 {
				t.Errorf("unexpected edits for a/a.go: %+v (all: %+v)", aEdits, got.Edits)
			}
			bEdits := editsFor(got.Edits, "/b/b.go")
			if len(bEdits) != 1 || bEdits[0].NewText != "NewFunc" ||
				bEdits[0].Range.Start.Line() != 6 || bEdits[0].Range.Start.Column() != 4 ||
				bEdits[0].Range.End.Line() != 6 || bEdits[0].Range.End.Column() != 11 {
				t.Errorf("unexpected edits for b/b.go: %+v (all: %+v)", bEdits, got.Edits)
			}
		}
		checkContent(t, aFile, "package a\n\nfunc OldFunc() {\n\tlocalVar := 1\n\t_ = localVar\n}\n")
	}

	// -pkg scoped target with -diff.
	{
		res := gopls(t, multi, "rename", "-diff", "-pkg=example.com/a", "OldFunc", "NewFunc")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("-func OldFunc() {"))
		res.checkStdout(regexp.QuoteMeta("+func NewFunc() {"))
		res.checkStdout(regexp.QuoteMeta("-\ta.OldFunc()"))
		res.checkStdout(regexp.QuoteMeta("+\ta.NewFunc()"))
	}

	// 1-arg -pos point targeting a local variable with -diff.
	{
		res := gopls(t, multi, "rename", "-diff", "-pos=a/a.go:4:2", "renamedLocal")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("-\tlocalVar := 1"))
		res.checkStdout(regexp.QuoteMeta("+\trenamedLocal := 1"))
		res.checkStdout(regexp.QuoteMeta("-\t_ = localVar"))
		res.checkStdout(regexp.QuoteMeta("+\t_ = renamedLocal"))
	}

	// -pos file scope with symbol target, -w, and -json (writes to disk, pure JSON stdout).
	{
		res := gopls(t, multi, "rename", "-w", "-d", "-json", "-pos=a/a.go", "OldFunc", "NewFunc")
		res.checkExit(true)
		var got cmd.TransformationJSON
		if res.toJSON(&got) {
			if !got.Applied {
				t.Errorf("got Applied=false with -w, want true")
			}
			if len(got.Edits) != 2 {
				t.Fatalf("got edits for %d files, want 2: %+v", len(got.Edits), got.Edits)
			}
		}
		checkContent(t, aFile, "package a\n\nfunc NewFunc() {\n\tlocalVar := 1\n\t_ = localVar\n}\n")
		checkContent(t, bFile, "package b\n\nimport \"example.com/a\"\n\nfunc Caller() {\n\ta.NewFunc()\n}\n")
	}
}

// TestSymbols tests the 'symbols' subcommand (symbols.go).
func TestSymbols(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a.go --
package a
func f()
var v int
const c = 0
`)
	// no files
	{
		res := gopls(t, tree, "symbols")
		res.checkExit(false)
		res.checkStderr("expects 1 argument")
	}
	// success
	{
		res := gopls(t, tree, "symbols", "a.go:123:456") // (line/col ignored)
		res.checkExit(true)
		res.checkStdout("f Function 2:6-2:7")
		res.checkStdout("v Variable 3:5-3:6")
		res.checkStdout("c Constant 4:7-4:8")
	}
}

// TestSemtok tests the 'semtok' subcommand (semantictokens.go).
func TestSemtok(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a.go --
package a
func f()
var v int
const c = 0
`)
	// no files
	{
		res := gopls(t, tree, "semtok")
		res.checkExit(false)
		res.checkStderr("expected one file name")
	}
	// success
	{
		res := gopls(t, tree, "semtok", "a.go")
		res.checkExit(true)
		got := res.stdout
		want := `
/*⇒7,keyword,[]*/package /*⇒1,namespace,[]*/a
/*⇒4,keyword,[]*/func /*⇒1,function,[definition signature]*/f()
/*⇒3,keyword,[]*/var /*⇒1,variable,[definition static number]*/v /*⇒3,type,[defaultLibrary number]*/int
/*⇒5,keyword,[]*/const /*⇒1,variable,[definition readonly static number]*/c = /*⇒1,number,[]*/0
`[1:]
		if got != want {
			t.Errorf("semtok: got <<%s>>, want <<%s>>", got, want)
		}
	}
}

func TestStats(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a.go --
package a
-- b/b.go --
package b
-- testdata/foo.go --
package foo
`)

	// Trigger a bug report with a distinctive string
	// and check that it was durably recorded.
	oops := fmt.Sprintf("oops-%d", rand.Int())
	{
		env := []string{"TEST_GOPLS_BUG=" + oops}
		res := goplsWithEnv(t, tree, env, "execute")
		res.checkExit(true)
	}

	res := gopls(t, tree, "stats")
	res.checkExit(true)

	var stats cmd.StatsJSON
	if err := json.Unmarshal([]byte(res.stdout), &stats); err != nil {
		t.Fatalf("failed to unmarshal JSON output of stats command: %v", err)
	}

	// a few sanity checks
	checks := []struct {
		field string
		got   int
		want  int
	}{
		{
			"WorkspaceStats.Views[0].WorkspaceModules",
			stats.WorkspaceStats.Views[0].WorkspacePackages.Modules,
			1,
		},
		{
			"WorkspaceStats.Views[0].WorkspacePackages",
			stats.WorkspaceStats.Views[0].WorkspacePackages.Packages,
			2,
		},
		{"DirStats.Files", stats.DirStats.Files, 4},
		{"DirStats.GoFiles", stats.DirStats.GoFiles, 2},
		{"DirStats.ModFiles", stats.DirStats.ModFiles, 1},
		{"DirStats.TestdataFiles", stats.DirStats.TestdataFiles, 1},
	}
	for _, check := range checks {
		if check.got != check.want {
			t.Errorf("stats.%s = %d, want %d", check.field, check.got, check.want)
		}
	}

	// Check that we got a BugReport with the expected message.
	{
		got := fmt.Sprint(stats.BugReports)
		wants := []string{
			"cmd/execute.go", // File containing call to bug.Report
			oops,             // Description
		}
		for _, want := range wants {
			if !strings.Contains(got, want) {
				t.Errorf("BugReports does not contain %q. Got:<<%s>>", want, got)
				break
			}
		}
	}

	// Check that -anon suppresses fields containing user information.
	{
		res2 := gopls(t, tree, "stats", "-anon")
		res2.checkExit(true)

		var stats2 cmd.StatsJSON
		if err := json.Unmarshal([]byte(res2.stdout), &stats2); err != nil {
			t.Fatalf("failed to unmarshal JSON output of stats command: %v", err)
		}
		if got := len(stats2.BugReports); got > 0 {
			t.Errorf("Got %d bug reports with -anon, want 0. Reports:%+v", got, stats2.BugReports)
		}
		var stats2AsMap map[string]any
		if err := json.Unmarshal([]byte(res2.stdout), &stats2AsMap); err != nil {
			t.Fatalf("failed to unmarshal JSON output of stats command: %v", err)
		}
		// GOPACKAGESDRIVER is user information, but is ok to print zero value.
		if v, ok := stats2AsMap["GOPACKAGESDRIVER"]; ok && v != "" {
			t.Errorf(`Got GOPACKAGESDRIVER=(%v, %v); want ("", true(found))`, v, ok)
		}
	}

	// Check that -anon suppresses fields containing non-zero user information.
	{
		res3 := goplsWithEnv(t, tree, []string{"GOPACKAGESDRIVER=off"}, "stats", "-anon")
		res3.checkExit(true)

		var statsAsMap3 map[string]any
		if err := json.Unmarshal([]byte(res3.stdout), &statsAsMap3); err != nil {
			t.Fatalf("failed to unmarshal JSON output of stats command: %v", err)
		}
		// GOPACKAGESDRIVER is user information, want non-empty value to be omitted.
		if v, ok := statsAsMap3["GOPACKAGESDRIVER"]; ok {
			t.Errorf(`Got GOPACKAGESDRIVER=(%q, %v); want ("", false(not found))`, v, ok)
		}
	}
}

// TestCodeAction tests the 'codeaction' subcommand (codeaction.go).
func TestCodeAction(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a/a.go --
package a
type T int
func f() (int, string) { return }

-- a/b.go --
package a
import "io"
var _ io.Reader = C{}
type C struct{}
`)

	// no arguments
	{
		res := gopls(t, tree, "codeaction")
		res.checkExit(false)
		res.checkStderr("expects at least 1 argument")
	}
	// list code actions in file
	{
		res := gopls(t, tree, "codeaction", "a/a.go")
		res.checkExit(true)
		res.checkStdout(`edit	"Fill in return values" \[quickfix\]`)
		res.checkStdout(`command	"Browse documentation for package a" \[source.doc\]`)
	}
	// list code actions in file, filtering by title
	{
		res := gopls(t, tree, "codeaction", "-title=Browse.*doc", "a/a.go")
		res.checkExit(true)
		got := res.stdout
		want := `command	"Browse documentation for package a" [source.doc]` +
			"\n" +
			`command	"Browse gopls feature documentation" [gopls.doc.features]` +
			"\n"
		if got != want {
			t.Errorf("codeaction: got <<%s>>, want <<%s>>\nstderr:\n%s", got, want, res.stderr)
		}
	}
	// list code actions in file, filtering (hierarchically) by kind
	{
		res := gopls(t, tree, "codeaction", "-kind=source", "a/a.go")
		res.checkExit(true)
		got := res.stdout
		want := `command	"Browse documentation for package a" [source.doc]` +
			"\n" +
			`command	"Split package \"a\"" [source.splitPackage]` +
			"\n" +
			`command	"Show compiler optimization details for \"a\"" [source.toggleCompilerOptDetails]` +
			"\n"
		if got != want {
			t.Errorf("codeaction: got <<%s>>, want <<%s>>\nstderr:\n%s", got, want, res.stderr)
		}
	}
	// list code actions at position (of io.Reader)
	{
		res := gopls(t, tree, "codeaction", "a/b.go:#31")
		res.checkExit(true)
		res.checkStdout(`command	"Browse documentation for type io.Reader" \[source.doc]`)
	}
	// list quick fixes at position (of type T)
	{
		res := gopls(t, tree, "codeaction", "-kind=quickfix", "a/a.go:#15")
		res.checkExit(true)
		got := res.stdout
		want := `edit	"Fill in return values" [quickfix]` + "\n"
		if got != want {
			t.Errorf("codeaction: got <<%s>>, want <<%s>>\nstderr:\n%s", got, want, res.stderr)
		}
	}
	// success, with explicit CodeAction kind and diagnostics span.
	{
		res := gopls(t, tree, "codeaction", "-kind=quickfix", "-exec", "a/b.go:#40")
		res.checkExit(true)
		got := res.stdout
		want := `
package a

import "io"

var _ io.Reader = C{}

type C struct{}

// Read implements [io.Reader].
func (c C) Read(p []byte) (n int, err error) {
	panic("unimplemented")
}
`[1:]
		if got != want {
			t.Errorf("codeaction: got <<%s>>, want <<%s>>\nstderr:\n%s", got, want, res.stderr)
		}
	}
}

// TestInspect tests the 'inspect' subcommand (inspect.go).
func TestInspect(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a/a.go --
package a

// Doc for someFunctionName.
//
// Doc link to [someTypeName]
func someFunctionName() {
  var a int
  if a != 0 {
    panic(a)
  }
}

// Doc for someTypeName.
//
// More details are here.
type someTypeName struct {
	field int
}

func (someTypeName) helper() {}

// Doc comment for top level type group
type ( A int; B string )

// Doc comment for top level const group
const (
	// Doc for C
	C string = ""
)

-- a/b.go --
package a

func caller() {
	someFunctionName()
}
`)

	{ // no files
		res := gopls(t, tree, "inspect")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta(`inspect expects 1 argument (target)`))
	}
	{ // gopls resolve target error
		res := gopls(t, tree, "inspect", "example.com/b.someFunctionName")
		res.checkExit(false)
		res.checkStderr("package not found: example.com/b")
	}
	{ // Go file path or position passed as target (golang/go#83951)
		res := gopls(t, tree, "inspect", "-src", "./a/a.go")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta(`invalid target "./a/a.go": expected a symbol (e.g. pkg.Symbol), not a Go file path`))

		res = gopls(t, tree, "inspect", "a/a.go:6:6")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta(`invalid target "a/a.go:6:6": expected a symbol (e.g. pkg.Symbol), not a file position`))
	}
	{ // -pos without a positional target (at definition and call site)
		res := gopls(t, tree, "inspect", "-pos=a/a.go:6:6")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("a.go:6:6-22"))
		res.checkStdout("Doc for someFunctionName")
		res.checkStdout(regexp.QuoteMeta("func someFunctionName()"))

		// Inspecting a call site resolves to the callee's definition and source.
		res = gopls(t, tree, "inspect", "-src", "-pos=a/b.go:4:2")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("a.go:6:6-22"))
		res.checkStdout("Doc for someFunctionName")
		res.checkStdout(regexp.QuoteMeta("panic(a)"))
	}
	{ // -pos flag/argument conflict errors
		res := gopls(t, tree, "inspect", "-pkg=example.com/a", "-pos=a/a.go:6:6")
		res.checkExit(false)
		res.checkStderr("cannot use -pkg with -pos")

		res = gopls(t, tree, "inspect", "-pkg=example.com/a", "-pos=a/a.go", "someFunctionName")
		res.checkExit(false)
		res.checkStderr("cannot use -pkg with -pos")

		res = gopls(t, tree, "inspect", "-pos=a/a.go:6:6", "someFunctionName", "extra")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta("inspect with -pos expects 0 or 1 argument (target)"))

		res = gopls(t, tree, "inspect", "-pos=a/a.go")
		res.checkExit(false)
		res.checkStderr("-pos without a target symbol requires line:col or #offset coordinates")

		res = gopls(t, tree, "inspect", "-pos=a/a.go:6:6-22")
		res.checkExit(false)
		res.checkStderr("-pos without a target symbol must be a single point, not a range")
	}
	{ // success
		res := gopls(t, tree, "inspect", "example.com/a.someFunctionName")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("a.go:6:6-22"))             // Prints definition location
		res.checkStdout("Doc for someFunctionName")                  // Prints hover documentation
		res.checkStdoutOmits("Doc link to [someTypeName]")           // Doesn't print full docs
		res.checkStdout(regexp.QuoteMeta("func someFunctionName()")) // Prints signature
	}
	{ // gopls resolve relative target
		res := gopls(t, tree, "inspect", "a.someFunctionName")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("a.go:6:6-22")) // Prints definition location
	}
	{ // success with pkg flag
		res := gopls(t, tree, "inspect", "-pkg=example.com/a", "someFunctionName")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("a.go:6:6-22"))             // Prints definition location
		res.checkStdout("Doc for someFunctionName")                  // Prints hover documentation
		res.checkStdout(regexp.QuoteMeta("func someFunctionName()")) // Prints signature
	}
	{ // -pos with valid spans scopes the query to a.go
		for _, pos := range []string{"a/a.go", "a/a.go:6:6-22"} {
			res := gopls(t, tree, "inspect", "-pos="+pos, "someFunctionName")
			res.checkExit(true)
			res.checkStdout(regexp.QuoteMeta("a.go:6:6-22"))
		}
	}
	{ // -pos syntax errors are reported during flag parsing, with usage and non-zero exit code
		res := gopls(t, tree, "inspect", "-pos=a/a.go:abc", "someFunctionName")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta(`gopls inspect: invalid value "a/a.go:abc" for flag -pos: invalid line/column number "abc"`))
		res.checkStderr(regexp.QuoteMeta("Usage:\n  gopls [flags] inspect"))
	}
	{ // success with -src on function
		res := gopls(t, tree, "inspect", "-src", "-pkg=example.com/a", "someFunctionName")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("a.go:6:6-22"))             // Prints definition location
		res.checkStdout("Doc for someFunctionName")                  // Prints hover documentation
		res.checkStdout(regexp.QuoteMeta("func someFunctionName()")) // Prints signature
		res.checkStdout(regexp.QuoteMeta("panic(a)"))                // Prints body
	}
	{
		res := gopls(t, tree, "inspect", "-pkg=example.com/a", "someTypeName")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("a.go:16:6-18")) // Prints definition location
		res.checkStdout("Doc for someTypeName.")
		res.checkStdoutOmits("More details are here.")                // Doesn't include further paragraphs.
		res.checkStdout(regexp.QuoteMeta("type someTypeName struct")) // Prints signature
		// Signature of a type still includes its fields and methods
		res.checkStdout(regexp.QuoteMeta("field int"))
		res.checkStdout(regexp.QuoteMeta("func (someTypeName) helper()"))
	}
	{ // success with -src on struct (doesn't change output)
		res := gopls(t, tree, "inspect", "-src", "-pkg=example.com/a", "someTypeName")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("a.go:16:6-18")) // Prints definition location
		res.checkStdout("Doc for someTypeName")
		// Prints full code, but -src will not print methods
		res.checkStdout(regexp.QuoteMeta("type someTypeName struct {\n\tfield int\n}"))
		// TODO: We might want -src to print full src code of all methods as well.
		res.checkStdoutOmits("func (someTypeName) helper()")
	}
	{ // testing -full without markdown
		res := gopls(t, tree, "inspect", "-full", "-pkg=example.com/a", "someFunctionName")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("a.go:6:6-22")) // Prints definition location
		// Documentation doesn't use markdown but contains extra paragraphs.
		res.checkStdout(regexp.QuoteMeta("Doc link to [someTypeName]\n"))
	}
	{ // testing -full and -markdown
		res := gopls(t, tree, "inspect", "-full", "-markdown", "-pkg=example.com/a", "someFunctionName")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("a.go:6:6-22"))                         // Prints definition location
		res.checkStdout(regexp.QuoteMeta("[someTypeName]("))                     // Documentation uses markdown
		res.checkStdout(regexp.QuoteMeta("```go\nfunc someFunctionName()\n```")) // Prints signature
	}
	{ // testing json, markdown and full
		res := gopls(t, tree, "inspect", "-json", "-markdown", "-full", "-pkg=example.com/a", "someFunctionName")
		res.checkExit(true)
		var insp cmd.InspectJSON
		if !res.toJSON(&insp) {
			t.Error("res.toJSON failed")
		}
		if !strings.Contains(insp.Docs, "[someTypeName](") {
			t.Errorf(`Docs is not right. Expected: "[someTypeName](" (markdown) Got: "%s"`, insp.Docs)
		}
		if !strings.Contains(insp.Signature, "func someFunctionName()") {
			t.Errorf(`Signature is not right. Expected "func someFunctionName()" Got: "%s"`, insp.Signature)
		}
		if strings.Contains(insp.Signature, "```") {
			t.Errorf(`Signature isn't expected in markdown form, only Docs. Got: %s`, insp.Signature)
		}
	}
	// Testing grouped types
	{
		res := gopls(t, tree, "inspect", "-pkg=example.com/a", "B")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("a.go:23:15-16")) // Prints definition location
		// Prints top level type group doc comment, since there is no comment for the type itself.
		res.checkStdout("Doc comment for top level type group")
		// Without -src, signature print a type definition (includes "type" here).
		// This is different than w/ -src which prints the exact code, which omits "type".
		res.checkStdout(regexp.QuoteMeta("type B string"))
	}
	{
		// testing all extra flags
		res := gopls(t, tree, "inspect", "-src", "-markdown", "-pkg=example.com/a", "B")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("a.go:23:15-16")) // Prints definition location
		// Prints top level type group doc comment, since there is no comment for the type itself.
		res.checkStdout("Doc comment for top level type group")
		// Src prints just the type declaration being targeted, not whole decl.
		res.checkStdout(regexp.QuoteMeta("```go\nB string\n```"))
	}
	{
		// testing all extra flags
		res := gopls(t, tree, "inspect", "-src", "-markdown", "-pkg=example.com/a", "C")
		res.checkExit(true)
		res.checkStdout(regexp.QuoteMeta("a.go:28:2-3")) // Prints definition location
		// Prints doc comment for C.
		res.checkStdout("Doc for C")
		// Make sure the top level const group doc comment isn't printed, since we do have a doc comment.
		res.checkStdoutOmits("Doc comment for top level const group")
		// Src prints just the const declaration being targeted, not whole decl.
		res.checkStdout(regexp.QuoteMeta("```go\nC string = \"\"\n```"))
	}
}

// TestMoveDecl tests the 'move_decl' subcommand (move_decl.go).
func TestMoveDecl(t *testing.T) {
	t.Parallel()

	// Each case that moves a declaration starts from a fresh copy of this tree.
	const archive = `
-- go.mod --
module example.com
go 1.18

-- a/a.go --
package a

func Foo() int { return helper() }

func helper() int { return 1 }

func Bar() int { return 2 }

-- a/b.go --
package a

func useBar() int { return Bar() }

-- c/c.go --
package c

import "example.com/a"

var _ = a.Foo()
`
	// missing argument (destination file) and -pos validation errors
	{
		tree := writeTree(t, archive)
		res := gopls(t, tree, "move_decl", "example.com/a.Foo")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta(`move_decl expects at least 2 arguments (target(s), destination file), or 1 argument (destination file) with -pos`))
	}
	{
		tree := writeTree(t, archive)
		res := gopls(t, tree, "move_decl", "-pos=a/a.go", "a/b.go")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta(`-pos without a target symbol requires line:col or #offset coordinates`))
	}
	{
		tree := writeTree(t, archive)
		res := gopls(t, tree, "move_decl", "-pos=a/a.go:7:6-9", "a/b.go")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta(`-pos without a target symbol must be a single point, not a range`))
	}
	{
		tree := writeTree(t, archive)
		res := gopls(t, tree, "move_decl", "-pkg=example.com/a", "-pos=a/a.go:7:6", "a/b.go")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta(`cannot use -pkg with -pos`))
	}
	// resolve target error
	{
		tree := writeTree(t, archive)
		res := gopls(t, tree, "move_decl", "example.com/b.Foo", "b/b.go")
		res.checkExit(false)
		res.checkStderr("package not found: example.com/b")
	}
	// same-package move to an existing file, with -pos flag and no target argument
	{
		tree := writeTree(t, archive)
		res := gopls(t, tree, "move_decl", "-pos=a/a.go:7:6", "a/b.go")
		res.checkExit(true)
		checkContent(t, filepath.Join(tree, "a/a.go"), `package a

func Foo() int { return helper() }

func helper() int { return 1 }

`)
		checkContent(t, filepath.Join(tree, "a/b.go"), `package a

func useBar() int { return Bar() }

func Bar() int { return 2 }
`)
	}
	// same-package move to an existing file, with -pkg flag
	{
		tree := writeTree(t, archive)
		res := gopls(t, tree, "move_decl", "-pkg=example.com/a", "Bar", "a/b.go")
		res.checkExit(true)
		checkContent(t, filepath.Join(tree, "a/a.go"), `package a

func Foo() int { return helper() }

func helper() int { return 1 }

`)
		checkContent(t, filepath.Join(tree, "a/b.go"), `package a

func useBar() int { return Bar() }

func Bar() int { return 2 }
`)
	}
	// cross-package move to a new file (and package).
	// helper moves along with Foo, Bar stays put, and references in c
	// are updated.
	{
		tree := writeTree(t, archive)
		res := gopls(t, tree, "move_decl", "example.com/a.Foo", "d/d.go")
		res.checkExit(true)
		checkContent(t, filepath.Join(tree, "a/a.go"), `package a

func Bar() int { return 2 }

`)
		checkContent(t, filepath.Join(tree, "a/b.go"), `package a

func useBar() int { return Bar() }

`)
		checkContent(t, filepath.Join(tree, "d/d.go"), `package d

func Foo() int { return helper() }

func helper() int { return 1 }
`)
		checkContent(t, filepath.Join(tree, "c/c.go"), `package c

import "example.com/d"



var _ = d.Foo()
`)
	}
	// Relative target and destination are resolved against the current
	// directory, not the module root: run from a/, "../e/e.go" is e/e.go.
	{
		tree := writeTree(t, archive)
		res := gopls(t, filepath.Join(tree, "a"), "move_decl", "Bar", "../e/e.go")
		res.checkExit(true)
		checkContent(t, filepath.Join(tree, "a/a.go"), `package a

func Foo() int { return helper() }

func helper() int { return 1 }

`)
		checkContent(t, filepath.Join(tree, "a/b.go"), `package a

import "example.com/e"

func useBar() int { return e.Bar() }

`)
		checkContent(t, filepath.Join(tree, "e/e.go"), `package e

func Bar() int { return 2 }
`)
	}
	// several targets: Foo (with its dependency helper) and Bar both move,
	// and references to them are updated.
	{
		tree := writeTree(t, archive)
		res := gopls(t, tree, "move_decl", "example.com/a.Foo", "example.com/a.Bar", "d/d.go")
		res.checkExit(true)
		checkContent(t, filepath.Join(tree, "a/a.go"), `package a

`)
		checkContent(t, filepath.Join(tree, "a/b.go"), `package a

import "example.com/d"

func useBar() int { return d.Bar() }

`)
		checkContent(t, filepath.Join(tree, "d/d.go"), `package d

func Foo() int { return helper() }

func helper() int { return 1 }

func Bar() int { return 2 }
`)
	}
	// several targets must be declared in the same package
	{
		tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a/a.go --
package a

func A() {}

-- b/b.go --
package b

func B() {}
`)
		res := gopls(t, tree, "move_decl", "example.com/a.A", "example.com/b.B", "c/c.go")
		res.checkExit(false)
		res.checkStderr("cannot move declarations from more than one package")
	}
	// several targets in different files of the same package: useBar (in
	// b.go) brings its dependency Bar (in a.go) along.
	{
		tree := writeTree(t, archive)
		res := gopls(t, tree, "move_decl", "example.com/a.Foo", "example.com/a.useBar", "d/d.go")
		res.checkExit(true)
		checkContent(t, filepath.Join(tree, "a/a.go"), `package a

`)
		checkContent(t, filepath.Join(tree, "a/b.go"), `package a

`)
		checkContent(t, filepath.Join(tree, "d/d.go"), `package d

func Foo() int { return helper() }

func helper() int { return 1 }

func Bar() int { return 2 }

func useBar() int { return Bar() }
`)
	}
	// several targets in a non-test file and an internal test file of the
	// same package: both belong to the test variant "a [a.test]".
	{
		tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a/a.go --
package a

func Normal() int { return 1 }

-- a/a_test.go --
package a

import "testing"

func helper() int { return Normal() + 1 }

func TestHelper(t *testing.T) { _ = helper() }
`)
		res := gopls(t, tree, "move_decl", "example.com/a.Normal", "example.com/a.helper", "a/dest_test.go")
		res.checkExit(true)
		checkContent(t, filepath.Join(tree, "a/dest_test.go"), `package a

func Normal() int { return 1 }

func helper() int { return Normal() + 1 }
`)
	}
	// method target
	{
		const methods = `
-- go.mod --
module example.com
go 1.18

-- a/a.go --
package a

type T struct{}

func (T) M() int { return 1 }

func (T) N() int { return 2 }
`
		// To another package, the method brings its receiver type, and the
		// type brings its other methods.
		tree := writeTree(t, methods)
		res := gopls(t, tree, "move_decl", "example.com/a.T.M", "d/d.go")
		res.checkExit(true)
		checkContent(t, filepath.Join(tree, "d/d.go"), `package d

type T struct{}

func (T) M() int { return 1 }

func (T) N() int { return 2 }
`)
	}
}

// TestCalls tests the 'incoming-calls' and 'outgoing-calls' subcommands (calls.go).
func TestCalls(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a/a.go --
package a

type MyType int

func HelperA() {}

func HelperB() {}

func Target() {
	HelperA()
	HelperB()
}

func Caller1() {
	Target()
	Target()
}

-- b/b.go --
package b

import "example.com/a"

func Caller2() {
	a.Target()
}
`)

	// Argument and flag validation errors.
	{
		res := gopls(t, tree, "incoming-calls")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta(`incoming-calls expects 1 argument (target), or 0 arguments with -pos`))
	}
	{
		res := gopls(t, tree, "incoming-calls", "-pos=a/a.go")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta(`-pos without a target symbol requires line:col or #offset coordinates`))
	}
	{
		res := gopls(t, tree, "incoming-calls", "-pos=a/a.go:9:6-12")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta(`-pos without a target symbol must be a single point, not a range`))
	}
	{
		res := gopls(t, tree, "incoming-calls", "-pkg=example.com/a", "-pos=a/a.go:9:6")
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta(`cannot use -pkg with -pos`))
	}
	{
		res := gopls(t, tree, "outgoing-calls", "-context=-1", "example.com/a.Target")
		res.checkExit(false)
		res.checkStderr(`-context must not be negative`)
	}
	{
		res := gopls(t, tree, "incoming-calls", "-limit=-1", "example.com/a.Target")
		res.checkExit(false)
		res.checkStderr(`-limit must not be negative`)
	}
	{
		res := gopls(t, tree, "incoming-calls", "example.com/a.MyType")
		res.checkExit(false)
		res.checkStderr(`not a function`)
	}

	// incoming-calls and outgoing-calls with -pos and no target argument.
	{
		res := gopls(t, tree, "incoming-calls", "-pos=a/a.go:9:6")
		res.checkExit(true)
		res.checkStdout(
			`a\.go:14:6-13 Caller1`,
			`\t.*a\.go:15:2-8`,
			`\t.*a\.go:16:2-8`,
			`b\.go:5:6-13 Caller2`,
			`\t.*b\.go:6:4-10`,
		)
	}
	{
		res := gopls(t, tree, "outgoing-calls", "-pos=a/a.go:9:6")
		res.checkExit(true)
		res.checkStdout(
			`a\.go:5:6-13 HelperA`,
			`\t.*a\.go:10:2-9`,
			`a\.go:7:6-13 HelperB`,
			`\t.*a\.go:11:2-9`,
		)
	}

	// incoming-calls plain text with -pkg and multiple call sites.
	{
		res := gopls(t, tree, "incoming-calls", "-pkg=example.com/a", "Target")
		res.checkExit(true)
		res.checkStdout(
			`a\.go:14:6-13 Caller1`,
			`\t.*a\.go:15:2-8`,
			`\t.*a\.go:16:2-8`,
			`b\.go:5:6-13 Caller2`,
			`\t.*b\.go:6:4-10`,
		)
	}

	// incoming-calls with -context=2 and -limit=1.
	{
		res := gopls(t, tree, "incoming-calls", "-context=2", "-limit=1", "-pos=a/a.go", "Target")
		res.checkExit(true)
		res.checkStdoutExactLinesContain(
			`a\.go:14:6-13 Caller1`,
			`\t.*a\.go:15:2-8`,
			regexp.QuoteMeta("\t\t14: func Caller1() {"),
			regexp.QuoteMeta("\t\t15: \tTarget()"),
			regexp.QuoteMeta("\t\t16: \tTarget()"),
			"",
			`\t.*a\.go:16:2-8`,
			regexp.QuoteMeta("\t\t15: \tTarget()"),
			regexp.QuoteMeta("\t\t16: \tTarget()"),
			regexp.QuoteMeta("\t\t17: }"),
			"",
		)
		res.checkStdoutOmits("Caller2")
	}

	// incoming-calls -json without -context omits context field.
	{
		res := gopls(t, tree, "incoming-calls", "-json", "example.com/a.Target")
		res.checkExit(true)
		if strings.Contains(res.stdout, `"context"`) {
			t.Errorf("unexpected context field in JSON output: %s", res.stdout)
		}
		var got cmd.CallsJSON
		if res.toJSON(&got) {
			if len(got.Calls) != 2 {
				t.Fatalf("got %d incoming calls, want 2", len(got.Calls))
			}
			if got.Calls[0].Name != "Caller1" || len(got.Calls[0].Sites) != 2 {
				t.Errorf("Calls[0] = %+v, want Caller1 with 2 sites", got.Calls[0])
			}
			if got.Calls[1].Name != "Caller2" || len(got.Calls[1].Sites) != 1 {
				t.Errorf("Calls[1] = %+v, want Caller2 with 1 site", got.Calls[1])
			}
		}
	}

	// outgoing-calls plain text and -json with -context=1 and -limit=1.
	{
		res := gopls(t, tree, "outgoing-calls", "example.com/a.Target")
		res.checkExit(true)
		res.checkStdout(
			`a\.go:5:6-13 HelperA`,
			`\t.*a\.go:10:2-9`,
			`a\.go:7:6-13 HelperB`,
			`\t.*a\.go:11:2-9`,
		)
	}
	{
		res := gopls(t, tree, "outgoing-calls", "-json", "-context=1", "-limit=1", "example.com/a.Target")
		res.checkExit(true)
		var got cmd.CallsJSON
		if res.toJSON(&got) {
			if len(got.Calls) != 1 {
				t.Fatalf("got %d outgoing calls with -limit=1, want 1", len(got.Calls))
			}
			if got.Calls[0].Name != "HelperA" || len(got.Calls[0].Sites) != 1 {
				t.Fatalf("Calls[0] = %+v, want HelperA with 1 site", got.Calls[0])
			}
			if got.Calls[0].Sites[0].Context != "\tHelperA()" {
				t.Errorf("Sites[0].Context = %q, want %q", got.Calls[0].Sites[0].Context, "\tHelperA()")
			}
		}
	}

	// Leaf function has no outgoing calls and emits empty JSON array (not null).
	{
		res := gopls(t, tree, "outgoing-calls", "-json", "example.com/a.HelperA")
		res.checkExit(true)
		var got cmd.CallsJSON
		if res.toJSON(&got) {
			if got.Calls == nil || len(got.Calls) != 0 {
				t.Fatalf("got Calls=%v, want empty non-nil slice", got.Calls)
			}
		}
	}
}

// TestTypeHierarchy tests the 'super-types' and 'sub-types' subcommands (typehierarchy.go).
func TestTypeHierarchy(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a/a.go --
package a

type I interface {
	M()
}

type J interface {
	I
	N()
}

type T int

func (T) M() {}

func (T) Error() string { return "" }

type Empty struct{}

-- b/b.go --
package b

type U int

func (U) M() {}
`)

	// Argument, flag, and non-type validation errors.
	for _, tc := range []struct {
		args    []string
		wantErr string
	}{
		{[]string{"sub-types"}, `sub-types expects 1 argument (target), or 0 arguments with -pos`},
		{[]string{"super-types"}, `super-types expects 1 argument (target), or 0 arguments with -pos`},
		{[]string{"sub-types", "example.com/a.I", "extra"}, `sub-types expects 1 argument (target), or 0 arguments with -pos`},
		{[]string{"super-types", "-pos=a/a.go:3:6", "I", "extra"}, `super-types with -pos expects 0 or 1 argument (target)`},
		{[]string{"sub-types", "-pos=a/a.go"}, `-pos without a target symbol requires line:col or #offset coordinates`},
		{[]string{"sub-types", "-pos=a/a.go:3:6-7"}, `-pos without a target symbol must be a single point, not a range`},
		{[]string{"sub-types", "-pkg=example.com/a", "-pos=a/a.go:3:6", "I"}, `cannot use -pkg with -pos`},
		{[]string{"sub-types", "-context=-1", "example.com/a.I"}, `-context must not be negative`},
		{[]string{"super-types", "-limit=-1", "example.com/a.T"}, `-limit must not be negative`},
		{[]string{"sub-types", "example.com/a.I.M"}, `not a type name`},
	} {
		res := gopls(t, tree, tc.args...)
		res.checkExit(false)
		res.checkStderr(regexp.QuoteMeta(tc.wantErr))
	}

	// Subtypes via -pos across packages (both interface and concrete kinds).
	{
		res := gopls(t, tree, "sub-types", "-pos=a/a.go:3:6")
		res.checkExit(true)
		res.checkStdoutExactLinesContain(
			`a\.go:7:6-7 implemented-by example\.com/a\.J \(interface\)`,
			`a\.go:12:6-7 implemented-by example\.com/a\.T \(concrete\)`,
			`b\.go:3:6-7 implemented-by example\.com/b\.U \(concrete\)`,
		)
	}
	// Subtypes with -context and -limit (plain text and -json).
	{
		res := gopls(t, tree, "sub-types", "-context=1", "-limit=1", "example.com/a.I")
		res.checkExit(true)
		res.checkStdoutExactLinesContain(
			`a\.go:7:6-7 implemented-by example\.com/a\.J \(interface\)`,
			regexp.QuoteMeta("\t7: type J interface {"),
			``,
			regexp.QuoteMeta("(showing 1 of 3 subtypes)"),
		)
	}
	{
		res := gopls(t, tree, "sub-types", "-json", "-context=1", "-limit=1", "example.com/a.I")
		res.checkExit(true)
		var got cmd.TypeHierarchyJSON
		if res.toJSON(&got) {
			if len(got.Types) != 1 || got.Total != 3 {
				t.Fatalf("got %d types, total %d; want 1, 3: %+v", len(got.Types), got.Total, got)
			}
			item := got.Types[0]
			if !strings.HasSuffix(filepath.ToSlash(fmt.Sprint(item.Location)), "a.go:7:6-7") ||
				item.Name != "example.com/a.J" || item.Kind != "interface" ||
				item.Relation != "implemented-by" || item.Context != "type J interface {" {
				t.Errorf("unexpected Types[0]: %+v", item)
			}
		}
	}

	// Supertypes of an interface with -pkg and via -pos.
	{
		res := gopls(t, tree, "super-types", "-pkg=example.com/a", "J")
		res.checkExit(true)
		res.checkStdoutExactLinesContain(
			`a\.go:3:6-7 implements example\.com/a\.I \(interface\)`,
		)
	}
	{
		res := gopls(t, tree, "super-types", "-pos=a/a.go:7:6")
		res.checkExit(true)
		res.checkStdoutExactLinesContain(
			`a\.go:3:6-7 implements example\.com/a\.I \(interface\)`,
		)
	}
	// Supertypes of a concrete type in -json (includes builtin error, omits context).
	{
		res := gopls(t, tree, "super-types", "-json", "example.com/a.T")
		res.checkExit(true)
		if strings.Contains(res.stdout, `"context"`) {
			t.Errorf("unexpected context field in JSON output: %s", res.stdout)
		}
		var got cmd.TypeHierarchyJSON
		if res.toJSON(&got) {
			var foundI, foundErr bool
			for _, item := range got.Types {
				if item.Relation != "implements" || item.Kind != "interface" {
					t.Errorf("unexpected relation/kind: %+v", item)
				}
				switch item.Name {
				case "example.com/a.I":
					foundI = strings.HasSuffix(filepath.ToSlash(fmt.Sprint(item.Location)), "a.go:3:6-7")
				case "error":
					foundErr = strings.Contains(filepath.ToSlash(fmt.Sprint(item.Location)), "builtin.go:")
				}
			}
			if !foundI || !foundErr {
				t.Errorf("want example.com/a.I and builtin error in %+v", got.Types)
			}
		}
	}
	// Supertypes with -limit prints truncation summary.
	{
		res := gopls(t, tree, "super-types", "-limit=1", "example.com/a.T")
		res.checkExit(true)
		res.checkStdout(`\(showing 1 of \d+ supertypes\)`)
	}

	// Empty results (plain text and non-nil empty JSON array for both subcommands).
	{
		res := gopls(t, tree, "sub-types", "example.com/a.T")
		res.checkExit(true)
		res.checkStdoutExactLinesContain("no subtypes found")
	}
	{
		res := gopls(t, tree, "super-types", "example.com/a.Empty")
		res.checkExit(true)
		res.checkStdoutExactLinesContain("no supertypes found")
	}
	{
		res := gopls(t, tree, "sub-types", "-json", "example.com/a.T")
		res.checkExit(true)
		var got cmd.TypeHierarchyJSON
		if res.toJSON(&got) && (got.Types == nil || len(got.Types) != 0 || got.Total != 0) {
			t.Errorf("got %+v, want empty non-nil slice and total 0", got)
		}
	}
	{
		res := gopls(t, tree, "super-types", "-json", "example.com/a.Empty")
		res.checkExit(true)
		var got cmd.TypeHierarchyJSON
		if res.toJSON(&got) && (got.Types == nil || len(got.Types) != 0 || got.Total != 0) {
			t.Errorf("got %+v, want empty non-nil slice and total 0", got)
		}
	}
}

// TestWorkspaceSymbol tests the 'workspace_symbol' subcommand (workspace_symbol.go).
func TestWorkspaceSymbol(t *testing.T) {
	t.Parallel()

	tree := writeTree(t, `
-- go.mod --
module example.com
go 1.18

-- a.go --
package a
func someFunctionName()
`)
	// no files
	{
		res := gopls(t, tree, "workspace_symbol")
		res.checkExit(false)
		res.checkStderr("expects 1 argument")
	}
	// success
	{
		res := gopls(t, tree, "workspace_symbol", "meFun")
		res.checkExit(true)
		res.checkStdout("a.go:2:6-22 someFunctionName Function")
	}
}

func TestCommandLineErrors(t *testing.T) {
	testenv.NeedsGoBuild(t)
	t.Parallel()
	tree := writeTree(t, "")
	for _, tc := range []struct {
		name     string
		args     []string
		wantErrs []string
	}{
		{
			name:     "MissingPositionalArgShowsUsage",
			args:     []string{"definition"},
			wantErrs: []string{"definition expects 1 argument", "Usage:\n  gopls \\[flags\\] definition \\[definition-flags\\] <position>"},
		},
		{
			name:     "GlobalFlagAfterServe",
			args:     []string{"serve", "-otel=http://localhost:4318"},
			wantErrs: []string{`flag -otel must be placed before subcommand serve \(after gopls\)`},
		},
		{
			name:     "MisplacedContainerFlag",
			args:     []string{"remote", "-remote=localhost:12345", "sessions"},
			wantErrs: []string{`flag -remote must be placed before subcommand remote \(after gopls\)`},
		},

		{
			name:     "UnknownSubcommandFlag",
			args:     []string{"-v", "execute", "-unknown"},
			wantErrs: []string{"flag provided but not defined: -unknown"},
		},
		{
			name:     "GlobalFlagAfterSubcommand",
			args:     []string{"references", "-v", "./gopls/main.go:35:8"},
			wantErrs: []string{`flag -v must be placed before subcommand references \(after gopls\)`},
		},
		{
			name:     "GlobalFlagAfterNestedSubcommand",
			args:     []string{"remote", "debug", "-v"},
			wantErrs: []string{`gopls remote debug: flag -v must be placed before subcommand debug \(after gopls\)`},
		},
		{
			name: "NestedSubcommandCLIErrorPrintsLeafUsage",
			args: []string{"remote", "debug", "a", "b"},
			wantErrs: []string{
				`expected at most 1 argument, got 2`,
				`gopls \[flags\] remote debug \[host:port\]`,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := gopls(t, tree, tc.args...)
			res.checkExit(false)
			for _, wantErr := range tc.wantErrs {
				res.checkStderr(wantErr)
			}
		})
	}
}

// TestLSPInput tests the 'lsp' subcommand (lsp.go).
func TestLSPInput(t *testing.T) {
	t.Parallel()

	const files = `
-- go.mod --
module example.com
go 1.18

-- a.go --
package a

func Helper() {}

func Caller() {
	Helper()
}
`

	t.Run("multi_message", func(t *testing.T) {
		t.Parallel()
		tree := writeTree(t, files)
		aPath := filepath.Join(tree, "a.go")
		origA := mustReadFile(t, aPath)
		aURI := protocol.URIFromPath(aPath)
		newPath := filepath.Join(tree, "new.go")
		if err := os.WriteFile(newPath, nil, 0666); err != nil {
			t.Fatal(err)
		}
		newURI := protocol.URIFromPath(newPath)

		largeText := "package a\n" + strings.Repeat("// padding line for >64KiB test\n", 2500) + "func Large() {}\n"
		didOpenParams, err := json.Marshal(protocol.DidOpenTextDocumentParams{
			TextDocument: protocol.TextDocumentItem{
				URI:        aURI,
				LanguageID: "go",
				Version:    1,
				Text:       largeText,
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		type wantLine struct {
			contains []string
			excludes []string
		}
		steps := []struct {
			in  string
			out []wantLine
		}{
			{in: fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":%s}`, didOpenParams)}, // >64 KiB didOpen overlay
			{in: ""}, // blank line skipped
			{ // CRLF + string ID
				in:  fmt.Sprintf(`{"jsonrpc":"2.0","id":"sym-1","method":"textDocument/documentSymbol","params":{"textDocument":{"uri":%q}}}`+"\r", aURI),
				out: []wantLine{{contains: []string{`"id":"sym-1"`, `"Large"`}}},
			},
			{ // unimplemented method returns JSON-RPC MethodNotFound (-32601)
				in:  fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"textDocument/declaration","params":{"textDocument":{"uri":%q},"position":{"line":0,"character":0}}}`, aURI),
				out: []wantLine{{contains: []string{`"id":2`, `-32601`}}},
			},
			{ // handler error
				in:  `{"jsonrpc":"2.0","id":3,"method":"workspace/executeCommand","params":{"command":"gopls.no_such_command"}}`,
				out: []wantLine{{contains: []string{`"id":3`, `"error"`}}},
			},
			{ // omitted params
				in:  `{"jsonrpc":"2.0","id":4,"method":"workspace/symbol"}`,
				out: []wantLine{{contains: []string{`"id":4`}, excludes: []string{`"error"`}}},
			},
			{ // notification triggering workspace/applyEdit
				in:  fmt.Sprintf(`{"jsonrpc":"2.0","method":"workspace/didCreateFiles","params":{"files":[{"uri":%q}]}}`, newURI),
				out: []wantLine{{contains: []string{`"method":"workspace/applyEdit"`, `"id":"gopls-lsp:1"`}}},
			},
			{ // request triggering workspace/applyEdit before its own response
				in: fmt.Sprintf(`{"jsonrpc":"2.0","id":5,"method":"workspace/executeCommand","params":{"command":"gopls.add_import","arguments":[{"ImportPath":"os","URI":%q}]}}`, aURI),
				out: []wantLine{
					{contains: []string{`"method":"workspace/applyEdit"`, `"id":"gopls-lsp:2"`}},
					{contains: []string{`"id":5`}, excludes: []string{`"error"`}},
				},
			},
		}

		var inLines []string
		var wantLines []wantLine
		for _, s := range steps {
			inLines = append(inLines, s.in)
			wantLines = append(wantLines, s.out...)
		}

		// Deliberately omit trailing newline to cover EOF without '\n'.
		inFile := filepath.Join(tree, "input.jsonl")
		if err := os.WriteFile(inFile, []byte(strings.Join(inLines, "\n")), 0666); err != nil {
			t.Fatal(err)
		}

		res := gopls(t, tree, "lsp", "-input="+inFile)
		res.checkExit(true)

		gotLines := strings.Split(strings.TrimSuffix(res.stdout, "\n"), "\n")
		if len(gotLines) != len(wantLines) {
			t.Fatalf("got %d stdout lines, want %d:\n%s", len(gotLines), len(wantLines), res.stdout)
		}
		for i, want := range wantLines {
			got := gotLines[i]
			for _, sub := range want.contains {
				if !strings.Contains(got, sub) {
					t.Errorf("line %d = %s, want substring %q", i, got, sub)
				}
			}
			for _, sub := range want.excludes {
				if strings.Contains(got, sub) {
					t.Errorf("line %d = %s, unexpected substring %q", i, got, sub)
				}
			}
		}
		// applyEdit requests are printed to stdout without modifying files on disk.
		checkContent(t, newPath, "")
		checkContent(t, aPath, origA)
	})

	// Failing notification: prints line number to stderr, processes remaining lines, exits non-zero.
	t.Run("failing_notification", func(t *testing.T) {
		t.Parallel()
		tree := writeTree(t, files)
		aURI := protocol.URIFromPath(filepath.Join(tree, "a.go"))
		input := strings.Join([]string{
			`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":"not-an-object"}`,
			fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"textDocument/documentSymbol","params":{"textDocument":{"uri":%q}}}`, aURI),
		}, "\n") + "\n"
		inFile := filepath.Join(tree, "input.jsonl")
		if err := os.WriteFile(inFile, []byte(input), 0666); err != nil {
			t.Fatal(err)
		}
		res := gopls(t, tree, "lsp", "-input="+inFile)
		res.checkExit(false)
		res.checkStderr(`line 1:`)
		res.checkStdout(`"id":1`)
	})

	// -remote=auto parity with in-process execution.
	t.Run("remote_parity", func(t *testing.T) {
		t.Parallel()
		needsAutoRemote(t)
		tree := writeTree(t, files)
		xdg := runtimeDir(t)
		env := []string{"XDG_RUNTIME_DIR=" + xdg}
		aURI := protocol.URIFromPath(filepath.Join(tree, "a.go"))
		input := strings.Join([]string{
			fmt.Sprintf(`{"jsonrpc":"2.0","method":"workspace/didChangeWatchedFiles","params":{"changes":[{"uri":%q,"type":2}]}}`, aURI),
			fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"textDocument/documentSymbol","params":{"textDocument":{"uri":%q}}}`, aURI),
			fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"textDocument/declaration","params":{"textDocument":{"uri":%q},"position":{"line":0,"character":0}}}`, aURI),
			fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"workspace/executeCommand","params":{"command":"gopls.add_import","arguments":[{"ImportPath":"os","URI":%q}]}}`, aURI),
		}, "\n") + "\n"
		inFile := filepath.Join(tree, "input.jsonl")
		if err := os.WriteFile(inFile, []byte(input), 0666); err != nil {
			t.Fatal(err)
		}
		want := gopls(t, tree, "lsp", "-input="+inFile)
		want.checkExit(true)
		if want.stdout == "" {
			t.Fatal("in-process stdout is empty")
		}

		got := goplsWithEnv(t, tree, env, "-remote=auto;lsp1", "-remote.listen.timeout="+listenTimeout, "lsp", "-input="+inFile)
		got.checkExit(true)
		if diff := cmp.Diff(want.stdout, got.stdout); diff != "" {
			t.Errorf("-remote stdout mismatch (-want +got):\n%s", diff)
		}
	})

	// Invalid lines and CLI argument errors.
	t.Run("invalid_lines", func(t *testing.T) {
		t.Parallel()
		tree := writeTree(t, files)
		aURI := protocol.URIFromPath(filepath.Join(tree, "a.go"))

		res := gopls(t, tree, "lsp")
		res.checkExit(false)
		res.checkStderr(`-input`)

		res = gopls(t, tree, "lsp", "-input=-", "extra")
		res.checkExit(false)
		res.checkStderr(`positional`)

		for _, tc := range []struct {
			name    string
			line    string
			wantErr string
		}{
			{"malformed_json", `{not json`, `invalid character`},
			{"response", `{"jsonrpc":"2.0","id":1,"result":null}`, `unexpected JSON-RPC response`},
			{"non_server_method", `{"jsonrpc":"2.0","id":1,"method":"workspace/applyEdit","params":{}}`, `unknown or non-server method`},
			{"lifecycle_initialize", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, `lifecycle method`},
			{"notification_with_id", fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, aURI), `is a notification`},
			{"request_without_id", fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/documentSymbol","params":{"textDocument":{"uri":%q}}}`, aURI), `is a request`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				inFile := filepath.Join(t.TempDir(), tc.name+".jsonl")
				// Leading blank line verifies 1-based line numbering.
				if err := os.WriteFile(inFile, []byte("\n"+tc.line+"\n"), 0666); err != nil {
					t.Fatal(err)
				}
				res := gopls(t, tree, "lsp", "-input="+inFile)
				res.checkExit(false)
				res.checkStderr(`line 2:`, tc.wantErr)
			})
		}
	})

	// Streaming stdin pipe: write request 1, read response 1, then write request 2.
	t.Run("streaming_stdin", func(t *testing.T) {
		t.Parallel()
		testenv.NeedsTool(t, "go")
		tree := writeTree(t, files)
		aURI := protocol.URIFromPath(filepath.Join(tree, "a.go"))

		cmd := exec.CommandContext(t.Context(), os.Args[0], "lsp", "-input=-")
		cmd.Env = append(os.Environ(), "ENTRYPOINT=goplsMain", "GOPACKAGESDRIVER=off")
		cmd.Dir = tree
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdoutPipe, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		var waited bool
		t.Cleanup(func() {
			stdin.Close()
			if !waited {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
			if t.Failed() && stderr.Len() > 0 {
				t.Logf("gopls stderr:\n%s", stderr.String())
			}
		})

		// Read each response before writing the next request to verify per-line flushing.
		out := bufio.NewReader(stdoutPipe)
		for _, id := range []int{1, 2} {
			req := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"textDocument/documentSymbol","params":{"textDocument":{"uri":%q}}}`+"\n", id, aURI)
			if _, err := io.WriteString(stdin, req); err != nil {
				t.Fatal(err)
			}
			resp, err := out.ReadString('\n')
			if err != nil {
				t.Fatalf("reading response %d: %v", id, err)
			}
			if !strings.Contains(resp, fmt.Sprintf(`"id":%d`, id)) || !strings.Contains(resp, `"Helper"`) {
				t.Errorf("response %d = %s, want id:%d with Helper", id, resp, id)
			}
		}

		if err := stdin.Close(); err != nil {
			t.Fatal(err)
		}
		err = cmd.Wait()
		waited = true
		if err != nil {
			t.Fatalf("gopls lsp exited with error: %v (stderr: %s)", err, stderr.String())
		}
	})
}

// -- test framework --

func TestMain(m *testing.M) {
	switch os.Getenv("ENTRYPOINT") {
	case "goplsMain":
		goplsMain()
	default:
		os.Exit(m.Run())
	}
}

// This function is a stand-in for gopls.main in ../../../../main.go.
func goplsMain() {
	// Panic on bugs (unlike the production gopls command),
	// except in tests that inject calls to bug.Report.
	if os.Getenv("TEST_GOPLS_BUG") == "" {
		bug.PanicOnBugs = true
	}

	if v := os.Getenv("TEST_GOPLS_VERSION"); v != "" {
		version.VersionOverride = v
	}

	cmd.Main()
}

// writeTree extracts a txtar archive into a new directory and returns its path.
func writeTree(t *testing.T, archive string) string {
	root := t.TempDir()

	// This unfortunate step is required because gopls output
	// expands symbolic links in its input file names (arguably it
	// should not), and on macOS the temp dir is in /var -> private/var.
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range txtar.Parse([]byte(archive)).Files {
		filename := filepath.Join(root, f.Name)
		if err := os.MkdirAll(filepath.Dir(filename), 0777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, f.Data, 0666); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// gopls executes gopls in a child process.
func gopls(t *testing.T, dir string, args ...string) *result {
	return goplsWithEnv(t, dir, nil, args...)
}

func goplsWithEnv(t *testing.T, dir string, env []string, args ...string) *result {
	testenv.NeedsTool(t, "go")

	// Catch inadvertent use of dir=".", which would make
	// the ReplaceAll below unpredictable.
	if !filepath.IsAbs(dir) {
		t.Fatalf("dir is not absolute: %s", dir)
	}

	goplsCmd := exec.Command(os.Args[0], args...)
	goplsCmd.Env = append(os.Environ(), "ENTRYPOINT=goplsMain")
	goplsCmd.Env = append(goplsCmd.Env, "GOPACKAGESDRIVER=off")
	goplsCmd.Env = append(goplsCmd.Env, env...)
	goplsCmd.Dir = dir
	goplsCmd.Stdout = new(bytes.Buffer)
	goplsCmd.Stderr = new(bytes.Buffer)

	cmdErr := goplsCmd.Run()

	stdout := strings.ReplaceAll(fmt.Sprint(goplsCmd.Stdout), dir, ".")
	stderr := strings.ReplaceAll(fmt.Sprint(goplsCmd.Stderr), dir, ".")
	exitcode := 0
	if cmdErr != nil {
		if exitErr, ok := cmdErr.(*exec.ExitError); ok {
			exitcode = exitErr.ExitCode()
		} else {
			stderr = cmdErr.Error() // (execve failure)
			exitcode = -1
		}
	}
	res := &result{
		t:        t,
		command:  "gopls " + strings.Join(args, " "),
		exitcode: exitcode,
		stdout:   stdout,
		stderr:   stderr,
	}
	if false {
		t.Log(res)
	}
	return res
}

// A result holds the result of a gopls invocation, and provides assertion helpers.
type result struct {
	t              *testing.T
	command        string
	exitcode       int
	stdout, stderr string
}

func (res *result) String() string {
	return fmt.Sprintf("%s: exit=%d stdout=<<%s>> stderr=<<%s>>",
		res.command, res.exitcode, res.stdout, res.stderr)
}

// checkExit asserts that gopls returned the expected exit code.
// All non-zero exit codes are considered failure. We do not attempt to
// distinguish them as it is fragile and non-portable.
func (res *result) checkExit(success bool) {
	res.t.Helper()
	if (res.exitcode == 0) != success {
		res.t.Errorf("%s: exited with code %d, want success: %t (%s)",
			res.command, res.exitcode, success, res)
	}
}

// checkStdoutExactLinesContain takes a list of patterns, where each pattern
// must sequentially match each line on stdout. The stdout is expected to end
// on a new line, so don't include that in the list of patterns passed in.
func (res *result) checkStdoutExactLinesContain(patterns ...string) {
	res.t.Helper()
	anyCharsOnFirstLine := `^[^\r\n]*`
	endOfCurrentLine := `[^\r\n]*\n`
	newPats := make([]string, len(patterns)+1)
	for i, pat := range patterns {
		newPats[i] = anyCharsOnFirstLine + pat + endOfCurrentLine
	}
	newPats[len(patterns)] = "^$"
	res.checkStdout(newPats...)
}

// checkStdout asserts that the gopls standard output matches the patterns.
// The patterns must match in order passed in.
func (res *result) checkStdout(patterns ...string) {
	res.t.Helper()
	res.checkOutput("stdout", res.stdout, patterns...)
}

// checkStdoutOmits asserts that the gopls standard output doesn't contain the string.
func (res *result) checkStdoutOmits(s string) {
	res.t.Helper()
	if strings.Contains(res.stdout, s) {
		res.t.Errorf("%s: stdout contains unwanted %q; got <<%s>>", res.command, s, res.stdout)
	}
}

// checkStderr asserts that the gopls standard error matches the pattern.
// The patterns must match in order passed in.
func (res *result) checkStderr(patterns ...string) {
	res.t.Helper()
	res.checkOutput("stderr", res.stderr, patterns...)
}

func (res *result) checkOutput(name, content string, patterns ...string) {
	res.t.Helper()
	offset := 0
	for i, pattern := range patterns {
		re, err := regexp.Compile(pattern)
		if err != nil {
			res.t.Errorf("invalid regexp %q: %v", pattern, err)
			return
		}
		loc := re.FindStringIndex(content[offset:])
		if loc == nil {
			if i > 0 {
				if re.MatchString(content) {
					res.t.Errorf("%s: %s matched [%s] out of order (expected after [%s]); got <<%s>>",
						res.command, name, pattern, patterns[i-1], content)
				} else {
					res.t.Errorf("%s: %s does not match [%s]; got <<%s>>; matching on substr <<%s>>",
						res.command, name, pattern, content, content[offset:])
				}
			} else {
				res.t.Errorf("%s: %s does not match [%s]; got <<%s>>",
					res.command, name, pattern, content)
			}
			return
		}
		offset += loc[1]
	}
}

// toJSON decodes res.stdout as JSON into to *ptr and reports its success.
func (res *result) toJSON(ptr any) bool {
	if err := json.Unmarshal([]byte(res.stdout), ptr); err != nil {
		res.t.Errorf("invalid JSON %v", err)
		return false
	}
	return true
}

// checkContent checks that the contents of the file are as expected.
func checkContent(t *testing.T, filename, want string) {
	data, err := os.ReadFile(filename)
	if err != nil {
		t.Error(err)
		return
	}
	if got := string(data); got != want {
		t.Errorf("content of %s is <<%s>>, want <<%s>>", filename, got, want)
	}
}
