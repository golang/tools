// Copyright 2018 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package analysistest_test

import (
	"fmt"
	"go/ast"
	"go/token"
	"log"
	"os"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
	"golang.org/x/tools/go/analysis/passes/findcall"
	"golang.org/x/tools/internal/testenv"
	"golang.org/x/tools/internal/testfiles"
	"golang.org/x/tools/txtar"
)

func init() {
	// Run() decides when tests use GOPATH mode or modules.
	// We turn off GOPROXY just for good measure.
	if err := os.Setenv("GOPROXY", "off"); err != nil {
		log.Fatal(err)
	}
}

// TestTheTest tests the analysistest testing infrastructure.
func TestTheTest(t *testing.T) {
	testenv.NeedsTool(t, "go")

	// We'll simulate a partly failing test of the findcall analysis,
	// which (by default) reports calls to functions named 'println'.
	findcall.Analyzer.Flags.Set("name", "println")

	filemap := map[string]string{
		"a/b.go": `package main // want package:"found"

func main() {
	// The expectation is ill-formed:
	print() // want: "diagnostic"
	print() // want foo"fact"
	print() // want foo:
	print() // want "\xZZ scan error"

	// A diagnostic is reported at this line, but the expectation doesn't match:
	println("hello, world") // want "wrong expectation text"

	// An unexpected diagnostic is reported at this line:
	println() // trigger an unexpected diagnostic

	// No diagnostic is reported at this line:
	print()	// want "unsatisfied expectation"

	// OK
	println("hello, world") // want "call of println"

	// OK /* */-form.
	println("안녕, 세계") /* want "call of println" */

	// OK  (nested comment)
	println("Γειά σου, Κόσμε") // some comment // want "call of println"

	// OK (nested comment in /**/)
	println("你好，世界") /* some comment // want "call of println" */

	// OK (multiple expectations on same line)
	println(); println() // want "call of println(...)" "call of println(...)"

	// A Line that is not formatted correctly in the golden file.
}

// OK (facts and diagnostics on same line)
func println(...interface{}) { println() } // want println:"found" "call of println(...)"

`,
		"a/b.go.golden": `package main // want package:"found"

func main() {
	// The expectation is ill-formed:
	print() // want: "diagnostic"
	print() // want foo"fact"
	print() // want foo:
	print() // want "\xZZ scan error"

	// A diagnostic is reported at this line, but the expectation doesn't match:
	println_TEST_("hello, world") // want "wrong expectation text"

	// An unexpected diagnostic is reported at this line:
	println_TEST_() // trigger an unexpected diagnostic

	// No diagnostic is reported at this line:
	print() // want "unsatisfied expectation"

	// OK
	println_TEST_("hello, world") // want "call of println"

	// OK /* */-form.
	println_TEST_("안녕, 세계") /* want "call of println" */

	// OK  (nested comment)
	println_TEST_("Γειά σου, Κόσμε") // some comment // want "call of println"

	// OK (nested comment in /**/)
	println_TEST_("你好，世界") /* some comment // want "call of println" */

	// OK (multiple expectations on same line)
	println_TEST_()
	println_TEST_() // want "call of println(...)" "call of println(...)"
	
			// A Line that is not formatted correctly in the golden file.
}

// OK (facts and diagnostics on same line)
func println(...interface{}) { println_TEST_() } // want println:"found" "call of println(...)"
`,
		"a/b_test.go": `package main

// Test file shouldn't mess with things (issue #40574)
`,
	}
	dir, cleanup, err := analysistest.WriteFiles(filemap)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	var got []string
	t2 := errorfunc(func(s string) { got = append(got, s) }) // a fake *testing.T
	analysistest.RunWithSuggestedFixes(t2, dir, findcall.Analyzer, "a")

	want := []string{
		`a/b.go:5: in 'want' comment: unexpected ":"`,
		`a/b.go:6: in 'want' comment: got String after foo, want ':'`,
		`a/b.go:7: in 'want' comment: got EOF, want regular expression`,
		`a/b.go:8: in 'want' comment: invalid char escape`,
		"a/b.go:11:9: diagnostic \"call of println(...)\" does not match pattern `wrong expectation text`",
		`a/b.go:14:9: unexpected diagnostic: call of println(...)`,
		"a/b.go:11: no diagnostic was reported matching `wrong expectation text`",
		"a/b.go:17: no diagnostic was reported matching `unsatisfied expectation`",
		// duplicate copies of each message from the test package (see issue #40574)
		`a/b.go:5: in 'want' comment: unexpected ":"`,
		`a/b.go:6: in 'want' comment: got String after foo, want ':'`,
		`a/b.go:7: in 'want' comment: got EOF, want regular expression`,
		`a/b.go:8: in 'want' comment: invalid char escape`,
		"a/b.go:11:9: diagnostic \"call of println(...)\" does not match pattern `wrong expectation text`",
		`a/b.go:14:9: unexpected diagnostic: call of println(...)`,
		"a/b.go:11: no diagnostic was reported matching `wrong expectation text`",
		"a/b.go:17: no diagnostic was reported matching `unsatisfied expectation`",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s",
			strings.Join(got, "\n"),
			strings.Join(want, "\n"))
	}
}

// TestNoEnd tests that a missing SuggestedFix.End position is
// correctly interpreted as if equal to SuggestedFix.Pos (see issue #64199).
func TestNoEnd(t *testing.T) {
	noend := &analysis.Analyzer{
		Name: "noend",
		Doc:  "inserts /*hello*/ before first decl",
		Run: func(pass *analysis.Pass) (any, error) {
			decl := pass.Files[0].Decls[0]
			pass.Report(analysis.Diagnostic{
				Pos:     decl.Pos(),
				End:     token.NoPos,
				Message: "say hello",
				SuggestedFixes: []analysis.SuggestedFix{{
					Message: "say hello",
					TextEdits: []analysis.TextEdit{
						{
							Pos:     decl.Pos(),
							End:     token.NoPos,
							NewText: []byte("/*hello*/"),
						},
					},
				}},
			})
			return nil, nil
		},
	}

	filemap := map[string]string{
		"a/a.go": `package a

func F() {} // want "say hello"`,
		"a/a.go.golden": `package a

/*hello*/
func F() {} // want "say hello"`,
	}
	dir, cleanup, err := analysistest.WriteFiles(filemap)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	analysistest.RunWithSuggestedFixes(t, dir, noend, "a")
}

func TestModule(t *testing.T) {
	const content = `
Test that analysis.pass.Module is populated.

-- go.mod --
module golang.org/fake/mod

go 1.21

require golang.org/xyz/fake v0.12.34

-- mod.go --
// We expect a module.Path and a module.GoVersion, but an empty module.Version.

package mod // want "golang.org/fake/mod,,1.21"

import "golang.org/xyz/fake/ver"

var _ ver.T

-- vendor/modules.txt --
# golang.org/xyz/fake v0.12.34
## explicit; go 1.18
golang.org/xyz/fake/ver

-- vendor/golang.org/xyz/fake/ver/ver.go --
// This package is vendored so that we can populate a non-empty
// Pass.Module.Version is in a test.

package ver //want "golang.org/xyz/fake,v0.12.34,1.18"

type T string
`
	fs, err := txtar.FS(txtar.Parse([]byte(content)))
	if err != nil {
		t.Fatal(err)
	}
	dir := testfiles.CopyToTmp(t, fs)

	filever := &analysis.Analyzer{
		Name: "mod",
		Doc:  "reports module information",
		Run: func(pass *analysis.Pass) (any, error) {
			msg := "no module info"
			if m := pass.Module; m != nil {
				msg = fmt.Sprintf("%s,%s,%s", m.Path, m.Version, m.GoVersion)
			}
			for _, file := range pass.Files {
				pass.Reportf(file.Package, "%s", msg)
			}
			return nil, nil
		},
	}
	analysistest.Run(t, dir, filever, "golang.org/fake/mod", "golang.org/xyz/fake/ver")
}

// TestCategoryCheck checks that RunWithSuggestedFixes requires a
// Diagnostic.Category for fixes without TextEdits only when it is
// called from within x/tools.
func TestCategoryCheck(t *testing.T) {
	testenv.NeedsTool(t, "go")

	lazyfix := &analysis.Analyzer{
		Name: "lazyfix",
		Doc:  "reports a fix without TextEdits or Category",
		Run: func(pass *analysis.Pass) (any, error) {
			pass.Report(analysis.Diagnostic{
				Pos:            pass.Files[0].Package,
				Message:        "lazy",
				SuggestedFixes: []analysis.SuggestedFix{{Message: "lazy fix"}},
			})
			return nil, nil
		},
	}
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{
		"a/a.go": `package a // want "lazy"`,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	var got []string
	t2 := errorfunc(func(s string) { got = append(got, s) }) // a fake *testing.T

	// Called directly from x/tools: the check applies.
	analysistest.RunWithSuggestedFixes(t2, dir, lazyfix, "a")
	want := []string{"missing Diagnostic.Category for SuggestedFix without TextEdits (gopls requires the category for the name of the fix command)"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("direct call: got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Called via reflection, so the immediate caller is in package
	// reflect, not x/tools: the check does not apply.
	got = nil
	reflect.ValueOf(analysistest.RunWithSuggestedFixes).Call([]reflect.Value{
		reflect.ValueOf(t2), reflect.ValueOf(dir), reflect.ValueOf(lazyfix), reflect.ValueOf("a"),
	})
	if len(got) > 0 {
		t.Errorf("call via reflection: got unexpected errors:\n%s", strings.Join(got, "\n"))
	}
}

// TestRelated tests expectations of related information.
func TestRelated(t *testing.T) {
	testenv.NeedsTool(t, "go")

	// The use analyzer reports each call use(x, y, ...), with
	// related information for the declaration of each argument.
	// It also reports line 2 of each .s file, with related
	// information for line 1.
	use := &analysis.Analyzer{
		Name: "use",
		Doc:  "reports calls to use, with related information for each argument",
		Run: func(pass *analysis.Pass) (any, error) {
			for _, filename := range pass.OtherFiles {
				data, err := os.ReadFile(filename)
				if err != nil {
					return nil, err
				}
				tf := pass.Fset.AddFile(filename, -1, len(data))
				tf.SetLinesForContent(data)
				pass.Report(analysis.Diagnostic{
					Pos:     tf.LineStart(2),
					Message: "asm",
					Related: []analysis.RelatedInformation{{Pos: tf.LineStart(1), Message: "line 1"}},
				})
			}
			for _, f := range pass.Files {
				ast.Inspect(f, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					id, ok := call.Fun.(*ast.Ident)
					if !ok || id.Name != "use" {
						return true
					}
					var related []analysis.RelatedInformation
					for _, arg := range call.Args {
						if sel, ok := arg.(*ast.SelectorExpr); ok {
							arg = sel.Sel
						}
						obj := pass.TypesInfo.Uses[arg.(*ast.Ident)]
						related = append(related, analysis.RelatedInformation{
							Pos:     obj.Pos(),
							Message: obj.Name() + " declared here",
						})
					}
					pass.Report(analysis.Diagnostic{
						Pos:     call.Pos(),
						Message: "use",
						Related: related,
					})
					return true
				})
			}
			return nil, nil
		},
	}

	dir, cleanup, err := analysistest.WriteFiles(map[string]string{
		"a/a.go": `package a

import "b"

func use(...any) {}

var x int // anchor x
var y int /* anchor y */
var w int // a comment // anchor w
var ns int //anchor ns
var unused int // anchor unused

// anchored: an ordinary comment, not an anchor.

func _() {
	// Good expectations.
	use(x)         // want "use"
	use(x)         // want "use" @x:"x declared"
	use(x, y, w)   // want "use" @x:"x" @y:"y" @w:"w"
	use(ns, z)     // want "use" @ns:` + "`ns declared`" + ` @z:"z declared"
	use(b.B)       // want "use" @*:"B declared"
	use()          // want "use"
	use(x); use(y) // want "use" @y:"y" "use" @x:"x"
	use(y); use(x) // want "use" "use" @y:"y"
	use(x); use(y) // want "use" "use" @y:"y"
	use(nil)       // want "use" @*:"nil declared"
	v := 0; use(v) // anchor v // want "use" @v:"v declared"
	u := 0; use(u) // note // anchor u // want "use" @u:"u declared"

	// Bad expectations.
	use(x)    // want "use" @y:"x"
	use(x)    // want "use" @x:"wrong"
	use(x, y) // want "use" @x:"x"
	use(y, x) // want "use" @x:"x" @y:"y"
	use(x)    // want "use" @nonesuch:"x"
	use(nil)  // want "use" @x:"nil"
	use(x)    // want "use" @y:"x" "use" @z:"x"
	use(x)    // want "other" @x:"x"
	use(x)

	// want @x:"x"
	// want x:"fact" @x:"x"
	// want "use" @x "x"
	// want "use" @1:"x"
	// want "use" @α:"x"
	// want "use" @x:"[bad"
}

// anchor x
// anchor 1x
// anchor p q
// anchor
`,
		"a/a.s": `// anchor asm1
// anchor asm2 // want "asm" @asm1:"line 1"
`,
		"a/z.go": `package a

var z int // anchor z
`,
		"b/b.go": `package b

var B int
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	var got []string
	t2 := errorfunc(func(s string) { got = append(got, s) }) // a fake *testing.T
	analysistest.Run(t2, dir, use, "a")

	want := []string{
		`a/a.go:41: in 'want' comment: @ must follow a diagnostic expectation`,
		`a/a.go:42: in 'want' comment: @ must follow a diagnostic expectation`,
		`a/a.go:43: in 'want' comment: got String after @x, want ':'`,
		`a/a.go:44: in 'want' comment: got Int after @, want anchor name or '*'`,
		`a/a.go:45: in 'want' comment: invalid anchor name "α"`,
		`a/a.go:46: in 'want' comment: error parsing regexp: missing closing ]: ` + "`[bad`",
		`a/a.go:49: anchor "x" already defined at a/a.go:7`,
		`a/a.go:50: in 'anchor' comment: want 'anchor name'`,
		`a/a.go:51: in 'anchor' comment: want 'anchor name'`,
		`a/a.go:52: in 'anchor' comment: want 'anchor name'`,
		`a/a.go:31:2: diagnostic "use": related[0] at a/a.go:7:5, not at anchor "y" (a/a.go:8)`,
		"a/a.go:32:2: diagnostic \"use\": related[0] message \"x declared here\" does not match pattern `wrong`",
		`a/a.go:33:2: diagnostic "use": got 2 related items, want 1`,
		`a/a.go:34:2: diagnostic "use": related[0] at a/a.go:8:5, not at anchor "x" (a/a.go:7)`,
		`a/a.go:35:2: diagnostic "use": related[0]: unknown anchor "nonesuch"`,
		`a/a.go:36:2: diagnostic "use": related[0] at -, not at anchor "x" (a/a.go:7)`,
		`a/a.go:37:2: diagnostic "use": related[0] at a/a.go:7:5, not at anchor "y" (a/a.go:8)`,
		"a/a.go:38:2: diagnostic \"use\" does not match pattern `other`",
		`a/a.go:39:2: unexpected diagnostic: use`,
		"a/a.go:31: no diagnostic was reported matching `use`",
		"a/a.go:32: no diagnostic was reported matching `use`",
		"a/a.go:33: no diagnostic was reported matching `use`",
		"a/a.go:34: no diagnostic was reported matching `use`",
		"a/a.go:35: no diagnostic was reported matching `use`",
		"a/a.go:36: no diagnostic was reported matching `use`",
		"a/a.go:37: no diagnostic was reported matching `use`",
		"a/a.go:37: no diagnostic was reported matching `use`",
		"a/a.go:38: no diagnostic was reported matching `other`",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s",
			strings.Join(got, "\n"),
			strings.Join(want, "\n"))
	}
}

type errorfunc func(string)

func (f errorfunc) Errorf(format string, args ...any) {
	f(fmt.Sprintf(format, args...))
}
