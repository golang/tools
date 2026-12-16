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
	"strconv"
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

type testFact struct{}

func (*testFact) AFact()         {}
func (*testFact) String() string { return "found" }

// newRelatedAnalyzer returns an analyzer that reports each call to
// report(msg, target1, relMsg1, ...) as a diagnostic with RelatedInformation.
// Each target resolves to its identifier's declaration position (or call.Pos()
// for "self", or token.NoPos for "nopos"). Functions with prefix "factfn" also
// receive a "found" object fact.
func newRelatedAnalyzer() *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:      "relatedtest",
		Doc:       "reports diagnostics with related information for report(...) calls",
		FactTypes: []analysis.Fact{new(testFact)},
		Run: func(pass *analysis.Pass) (any, error) {
			var runErr error
			for _, f := range pass.Files {
				ast.Inspect(f, func(n ast.Node) bool {
					if runErr != nil {
						return false
					}
					if fn, ok := n.(*ast.FuncDecl); ok && strings.HasPrefix(fn.Name.Name, "factfn") {
						if obj := pass.TypesInfo.Defs[fn.Name]; obj != nil {
							pass.ExportObjectFact(obj, new(testFact))
						}
					}
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					id, ok := call.Fun.(*ast.Ident)
					if !ok || id.Name != "report" || len(call.Args) == 0 {
						return true
					}
					msg, err := strconv.Unquote(call.Args[0].(*ast.BasicLit).Value)
					if err != nil {
						runErr = err
						return false
					}
					var related []analysis.RelatedInformation
					for i := 1; i+1 < len(call.Args); i += 2 {
						var pos token.Pos
						switch arg := call.Args[i].(type) {
						case *ast.Ident:
							switch arg.Name {
							case "self":
								pos = call.Pos()
							case "nopos":
								pos = token.NoPos
							default:
								pos = pass.TypesInfo.Uses[arg].Pos()
							}
						case *ast.SelectorExpr:
							pos = pass.TypesInfo.Uses[arg.Sel].Pos()
						default:
							runErr = fmt.Errorf("unsupported target %T", arg)
							return false
						}
						relMsg, err := strconv.Unquote(call.Args[i+1].(*ast.BasicLit).Value)
						if err != nil {
							runErr = err
							return false
						}
						related = append(related, analysis.RelatedInformation{
							Pos:     pos,
							Message: relMsg,
						})
					}
					pass.Report(analysis.Diagnostic{
						Pos:     call.Pos(),
						Message: msg,
						Related: related,
					})
					return true
				})
			}
			return nil, runErr
		},
	}
}

func TestRelatedInformation(t *testing.T) {
	testenv.NeedsTool(t, "go")

	filemap := map[string]string{
		"dep/dep.go": `package dep

var Ext int
`,
		"a/a.go": `package a

import "dep"

func report(msg string, related ...any) {}

var self, nopos, VExported int

// Ordinary comments starting with "anchor..." are ignored.
// anchored to start of line
// anchors are ignored
// anchor123 is not a directive

var (
	vBack      int // anchor back
	vNoSpace   int //anchor nospace
	vBlock     int /* anchor block */
	vNested    int // leading // anchor nested
	vNestedBlk int /* leading // anchor nestedblk */
	vAfterWord int // leading // anchored // anchor afterword
	vUnder     int // anchor _
	vComplex   int // anchor _a0_Z9
	vUpper     int // anchor A
	vUnused    int // anchor unused_anchor
)

func f() {
	// Backward, forward, and cross-file anchors.
	report("back", vBack, "see back")    // want "back" @back:"see back"
	report("fwd", vFwd, "see fwd")       // want "fwd" @fwd:"see fwd"
	report("cross", vOther, "see other") // want "cross" @other:"see other"

	// Anchor comment styles and valid identifier boundaries.
	report("styles1", vNoSpace, "ns", vBlock, "blk", vNested, "nest", vNestedBlk, "nblk") // want "styles1" @nospace:"ns" @block:"blk" @nested:"nest" @nestedblk:"nblk"
	report("styles2", vAfterWord, "aw", vUnder, "u", vComplex, "cx", vUpper, "up")        // want "styles2" @afterword:"aw" @_:"u" @_a0_Z9:"cx" @A:"up"

	// Reused anchor in order and raw string regexps.
	report("multi", vBack, "first (1)", vBack, "second (2)") // want "multi" @back:` + "`first \\([0-9]+\\)`" + ` @back:"second"

	// Wildcard anchor for external package position and token.NoPos.
	report("wild", dep.Ext, "in dep", nopos, "no pos", vBack, "local") // want "wild" @*:"in dep" @*:"no pos" @back:"local"

	// Related info ignored when 'want' omits '@' fields; anchor text in string literal ignored.
	report("ignored", vBack, "ignored1", dep.Ext, "ignored2") // want "ignored"
	report("msg // anchor fake")                              // want "msg // anchor fake"

	// Anchor and want on the same line.
	report("same1", self, "self1") // anchor same1 // want "same1" @same1:"self1"
	report("same2", self, "self2") /* anchor same2 */ // want "same2" @same2:"self2"
	report("same3", self, "self3") /* want "same3" @same3:"self3" */ // anchor same3

	// Multiple diagnostics on the same line (reversed order and constrained/unconstrained mix).
	report("dup", vOther, "second"); report("dup", vBack, "first")     // want "dup" @back:"first" "dup" @other:"second"
	report("mix", vBack, "specific"); report("mix", vOther, "any")     // want "mix" "mix" @back:"specific"
	report("mix2", vOther, "any"); report("mix2", vBack, "specific")   // want "mix2" "mix2" @back:"specific"

	// want +1 "delta" @back:"via delta"
	report("delta", vBack, "via delta")
}

func factfn() { report("withfact1", vBack, "r1") }  // want factfn:"found" "withfact1" @back:"r1"
func factfn2() { report("withfact2", vBack, "r2") } // want "withfact2" @back:"r2" factfn2:"found"

var vFwd int // anchor fwd
`,
		"a/b.go": `package a

var vOther int // anchor other

func g() {
	report("fromb", vBack, "in a.go") // want "fromb" @back:"in a.go"
}

//line virtual.go:100
var vVirt int // anchor virt

func h() {
	report("virtdiag", vVirt, "in virtual") // want "virtdiag" @virt:"in virtual"
}
`,
		"a/a_test.go": `package a

import "testing"

func TestCrossFileAnchor(t *testing.T) {
	report("intest", vBack, "defined in a.go") // want "intest" @back:"defined in a.go"
}
`,
		"a/ext_test.go": `package a_test

import (
	"a"
	"testing"
)

func report(msg string, related ...any) {}

func TestExternalPackageWildcard(t *testing.T) {
	report("ext", a.VExported, "in pkg a") // want "ext" @*:"in pkg a"
}
`,
	}

	dir, cleanup, err := analysistest.WriteFiles(filemap)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	analysistest.Run(t, dir, newRelatedAnalyzer(), "a")
}

func TestRelatedInformationModuleMode(t *testing.T) {
	testenv.NeedsTool(t, "go")

	const content = `
-- go.mod --
module example.com/relmod

go 1.21

-- a.go --
package relmod

func report(msg string, related ...any) {}

var vDef int // anchor def

func f() {
	report("inmod", vDef, "same file", vOther, "other file") // want "inmod" @def:"same file" @other:"other file"
}

-- b.go --
package relmod

var vOther int // anchor other
`
	fs, err := txtar.FS(txtar.Parse([]byte(content)))
	if err != nil {
		t.Fatal(err)
	}
	dir := testfiles.CopyToTmp(t, fs)
	analysistest.Run(t, dir, newRelatedAnalyzer(), "example.com/relmod")
}

func TestRelatedInformationErrors(t *testing.T) {
	testenv.NeedsTool(t, "go")

	filemap := map[string]string{
		"a/a.go": `package a

var vA int // anchor a
var vB int // anchor b
var nopos, VExported int

func report(msg string, related ...any) {}

// Malformed anchor comments:
var m1 int // anchor
var m2 int // anchor: foo
var m3 int // anchor 123
var m4 int // anchor *
var m5 int // anchor "foo"
var m6 int // anchor α
var m7 int // anchor foo bar
var m8 int // anchor foo-bar
var m9 int // anchor "\xZZ"
var m10 int // anchor foo "\xZZ"

// Duplicate anchors (same file and cross-file):
var d1 int // anchor dup
var d2 int // anchor dup
var d3 int // anchor crossdup

func factfn() {} // want factfn:"found" @a:"after fact"
func factfnMismatch() { report("withfact", vA, "actual") } // want factfnMismatch:"wrongfact" "withfact" @a:"expected"

func badSyntax() {
	_ = 0 // want @a:"no diag"
	_ = 0 // want "d" x:"f" @a:"after diag and fact"
	_ = 0 // want "d" @
	_ = 0 // want "d" @123:"num"
	_ = 0 // want "d" @α:"unicode"
	_ = 0 // want "d" @a "no colon"
	_ = 0 // want "d" @* "no colon star"
	_ = 0 // want "d" @a:
	_ = 0 // want "d" @a:"[unclosed"
	_ = 0 // want "d" @a:"\xZZ"
}

func mismatches() {
	report("unk1", vA, "ok") // want "unk1" @missing1:"ok"
	report("unk2", vA, "wrong") // want "unk2" @missing2:"right"
	// want +1 "unk3" @missing3:"ok"
	report("unk3", vA, "ok")
	report("unk4", vA, "r1", vB, "r2") // want "unk4" @missing4:"r1" @missing4:"r2"

	report("len0") // want "len0" @a:"r1"
	report("len1", vA, "r1") // want "len1" @a:"r1" @b:"r2"
	report("len2", vA, "r1", vB, "r2") // want "len2" @a:"r1"
	report("order", vB, "msgB", vA, "msgA") // want "order" @a:"msgA" @b:"msgB"
	report("wrongpos", vB, "msg") // want "wrongpos" @a:"msg"
	report("wrongfile", vA, "msg") // want "wrongfile" @otherSameLine:"msg"
	report("wrongmsg", vA, "actual") // want "wrongmsg" @a:"expected"
	report("wrongwild", vA, "actual") // want "wrongwild" @*:"expected"
	report("wrongboth", vB, "actual") // want "wrongboth" @a:"expected"
	report("badnopos", nopos, "msg") // want "badnopos" @a:"msg"
	report("same", vB, "bad"); report("same", vA, "good") // want "same" @a:"good"
	_ = 0 // want "missingdiag" @missing5:"r"
}
`,
		"a/b.go": `package a

var vOtherSameLine int // anchor otherSameLine
var vCrossDup int      // anchor crossdup
`,
		"a/ext_test.go": `package a_test

import (
	"a"
	"testing"
)

func report(msg string, related ...any) {}

func TestAnchorScopedToPackage(t *testing.T) {
	report("scoped", a.VExported, "in pkg a") // want "scoped" @a:"in pkg a"
}
`,
	}

	dir, cleanup, err := analysistest.WriteFiles(filemap)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	var got []string
	t2 := errorfunc(func(s string) { got = append(got, s) })
	analysistest.Run(t2, dir, newRelatedAnalyzer(), "a")

	want := []string{
		`a/a.go:10: in 'anchor' comment: got EOF, want anchor name`,
		`a/a.go:11: in 'anchor' comment: got ":", want anchor name`,
		`a/a.go:12: in 'anchor' comment: got Int, want anchor name`,
		`a/a.go:13: in 'anchor' comment: got "*", want anchor name`,
		`a/a.go:14: in 'anchor' comment: got String, want anchor name`,
		`a/a.go:15: in 'anchor' comment: invalid anchor name "α"`,
		`a/a.go:16: in 'anchor' comment: unexpected "bar"`,
		`a/a.go:17: in 'anchor' comment: unexpected "-"`,
		`a/a.go:18: in 'anchor' comment: invalid char escape`,
		`a/a.go:19: in 'anchor' comment: invalid char escape`,
		`a/a.go:23: duplicate anchor "dup" (already defined at a/a.go:22)`,
		`a/a.go:26: in 'want' comment: related information expectation must follow a diagnostic expectation`,
		`a/a.go:30: in 'want' comment: related information expectation must follow a diagnostic expectation`,
		`a/a.go:31: in 'want' comment: related information expectation must follow a diagnostic expectation`,
		`a/a.go:32: in 'want' comment: got EOF after '@', want anchor name or '*'`,
		`a/a.go:33: in 'want' comment: got Int after '@', want anchor name or '*'`,
		`a/a.go:34: in 'want' comment: invalid anchor name "α"`,
		`a/a.go:35: in 'want' comment: got String after @a, want ':'`,
		`a/a.go:36: in 'want' comment: got String after @*, want ':'`,
		`a/a.go:37: in 'want' comment: got EOF, want regular expression`,
		`a/a.go:38: in 'want' comment: error parsing regexp: missing closing ]: ` + "`[unclosed`",
		`a/a.go:39: in 'want' comment: invalid char escape`,
		`a/b.go:4: duplicate anchor "crossdup" (already defined at a/a.go:24)`,
		`a/a.go:43: unknown anchor "missing1"`,
		`a/a.go:44: unknown anchor "missing2"`,
		`a/a.go:45: unknown anchor "missing3"`,
		`a/a.go:47: unknown anchor "missing4"`,
		`a/a.go:60: unknown anchor "missing5"`,
		`a/a.go:27:25: diagnostic "withfact": related information[0] "actual" does not match pattern ` + "`expected`",
		`a/a.go:44:2: diagnostic "unk2": related information[0] "wrong" does not match pattern ` + "`right`",
		`a/a.go:49:2: diagnostic "len0": got 0 related information entries, want 1`,
		`a/a.go:50:2: diagnostic "len1": got 1 related information entries, want 2`,
		`a/a.go:51:2: diagnostic "len2": got 2 related information entries, want 1`,
		`a/a.go:52:2: diagnostic "order": related information[0] at a/a.go:4:5 does not match anchor "a" (a/a.go:3)`,
		`a/a.go:52:2: diagnostic "order": related information[0] "msgB" does not match pattern ` + "`msgA`",
		`a/a.go:52:2: diagnostic "order": related information[1] at a/a.go:3:5 does not match anchor "b" (a/a.go:4)`,
		`a/a.go:52:2: diagnostic "order": related information[1] "msgA" does not match pattern ` + "`msgB`",
		`a/a.go:53:2: diagnostic "wrongpos": related information[0] at a/a.go:4:5 does not match anchor "a" (a/a.go:3)`,
		`a/a.go:54:2: diagnostic "wrongfile": related information[0] at a/a.go:3:5 does not match anchor "otherSameLine" (a/b.go:3)`,
		`a/a.go:55:2: diagnostic "wrongmsg": related information[0] "actual" does not match pattern ` + "`expected`",
		`a/a.go:56:2: diagnostic "wrongwild": related information[0] "actual" does not match pattern ` + "`expected`",
		`a/a.go:57:2: diagnostic "wrongboth": related information[0] at a/a.go:4:5 does not match anchor "a" (a/a.go:3)`,
		`a/a.go:57:2: diagnostic "wrongboth": related information[0] "actual" does not match pattern ` + "`expected`",
		`a/a.go:58:2: diagnostic "badnopos": related information[0] at - does not match anchor "a" (a/a.go:3)`,
		`a/a.go:59:2: unexpected diagnostic: same`,
		`a/a.go:26:6: unexpected fact: found`,
		`a/a.go:27:6: fact "found" does not match pattern ` + "`wrongfact`",
		`a/a.go:27: no fact was reported matching ` + "`wrongfact`",
		`a/a.go:60: no diagnostic was reported matching ` + "`missingdiag`",
		`a/ext_test.go:11: unknown anchor "a"`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s",
			strings.Join(got, "\n"),
			strings.Join(want, "\n"))
	}
}

func TestRelatedInformationOtherFilesAndFixes(t *testing.T) {
	testenv.NeedsTool(t, "go")

	// Verify anchors work in non-Go OtherFiles (e.g. .s) as well as with RunWithSuggestedFixes.
	asmAnalyzer := &analysis.Analyzer{
		Name: "asmrelated",
		Doc:  "reports a diagnostic in a .s file referencing line 1 and a fix in a .go file",
		Run: func(pass *analysis.Pass) (any, error) {
			for _, name := range pass.OtherFiles {
				data, err := os.ReadFile(name)
				if err != nil {
					return nil, err
				}
				tf := pass.Fset.AddFile(name, -1, len(data))
				tf.SetLinesForContent(data)
				pass.Report(analysis.Diagnostic{
					Pos:     tf.LineStart(2),
					Message: "asm diag",
					Related: []analysis.RelatedInformation{{
						Pos:     tf.LineStart(1),
						Message: "asm origin",
					}},
				})
			}
			for _, f := range pass.Files {
				decl := f.Decls[0]
				pass.Report(analysis.Diagnostic{
					Pos:     decl.Pos(),
					Message: "fix diag",
					Related: []analysis.RelatedInformation{{
						Pos:     f.Package,
						Message: "package decl",
					}},
					SuggestedFixes: []analysis.SuggestedFix{{
						Message: "add comment",
						TextEdits: []analysis.TextEdit{{
							Pos:     decl.Pos(),
							End:     token.NoPos,
							NewText: []byte("/*ok*/"),
						}},
					}},
				})
			}
			return nil, nil
		},
	}

	filemap := map[string]string{
		"a/a.go": `package a // anchor pkg

func F() {} // want "fix diag" @pkg:"package decl"
`,
		"a/a.go.golden": `package a // anchor pkg

/*ok*/
func F() {} // want "fix diag" @pkg:"package decl"
`,
		"a/a.s": `// some comment // anchor asm_origin
// anchor asm_diag // want "asm diag" @asm_origin:"asm origin"
`,
	}

	dir, cleanup, err := analysistest.WriteFiles(filemap)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	analysistest.RunWithSuggestedFixes(t, dir, asmAnalyzer, "a")
}

type errorfunc func(string)

func (f errorfunc) Errorf(format string, args ...any) {
	f(fmt.Sprintf(format, args...))
}
