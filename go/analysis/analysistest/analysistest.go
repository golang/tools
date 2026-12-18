// Copyright 2018 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package analysistest provides utilities for testing analyzers.
package analysistest

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"go/types"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"text/scanner"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/analysis/internal"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/internal/analysis/driverutil"
	"golang.org/x/tools/internal/diff"
	"golang.org/x/tools/internal/testenv"
	"golang.org/x/tools/txtar"
)

// WriteFiles is a helper function that creates a temporary directory
// and populates it with a GOPATH-style project using filemap (which
// maps file names to contents). On success it returns the name of the
// directory and a cleanup function to delete it.
//
// TODO(adonovan): provide a newer version that accepts a testing.T,
// calls T.TempDir, and calls T.Fatal on any error, avoiding the need
// to return cleanup or err:
//
//	func WriteFilesToTmp(t *testing.T filemap map[string]string) string
func WriteFiles(filemap map[string]string) (dir string, cleanup func(), err error) {
	gopath, err := os.MkdirTemp("", "analysistest")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { os.RemoveAll(gopath) }

	for name, content := range filemap {
		filename := filepath.Join(gopath, "src", name)
		os.MkdirAll(filepath.Dir(filename), 0777) // ignore error
		if err := os.WriteFile(filename, []byte(content), 0666); err != nil {
			cleanup()
			return "", nil, err
		}
	}
	return gopath, cleanup, nil
}

// TestData returns the effective filename of
// the program's "testdata" directory.
// This function may be overridden by projects using
// an alternative build system (such as Blaze) that
// does not run a test in its package directory.
var TestData = func() string {
	testdata, err := filepath.Abs("testdata")
	if err != nil {
		log.Fatal(err)
	}
	return testdata
}

// Testing is an abstraction of a *testing.T.
type Testing interface {
	Errorf(format string, args ...any)
}

// RunWithSuggestedFixes behaves like Run, but additionally applies
// suggested fixes and verifies their output.
//
// It uses golden files, placed alongside each source file, to express
// the desired output: the expected transformation of file example.go
// is specified in file example.go.golden.
//
// Golden files may be of two forms: a plain Go source file, or a
// txtar archive.
//
// A plain Go source file indicates the expected result of applying
// all suggested fixes to the original file.
//
// A txtar archive specifies, in each section, the expected result of
// applying all suggested fixes of a given message to the original
// file; the name of the archive section is the fix's message. In this
// way, the various alternative fixes offered by a single diagnostic
// can be tested independently. Here's an example:
//
//	-- turn into single negation --
//	package pkg
//
//	func fn(b1, b2 bool) {
//		if !b1 { // want `negating a boolean twice`
//			println()
//		}
//	}
//
//	-- remove double negation --
//	package pkg
//
//	func fn(b1, b2 bool) {
//		if b1 { // want `negating a boolean twice`
//			println()
//		}
//	}
//
// # Conflicts
//
// Regardless of the form of the golden file, it is possible for
// multiple fixes to conflict, either because they overlap, or are
// close enough together that the particular diff algorithm cannot
// separate them.
//
// RunWithSuggestedFixes uses a simple three-way merge to accumulate
// fixes, similar to a git merge. The merge algorithm may be able to
// coalesce identical edits, for example duplicate imports of the same
// package. (Bear in mind that this is an editorial decision. In
// general, coalescing identical edits may not be correct: consider
// two statements that increment the same counter.)
//
// If there are conflicts, the test fails. In any case, the
// non-conflicting edits will be compared against the expected output.
// In this situation, we recommend that you increase the textual
// separation between conflicting parts or, if that fails, split
// your tests into smaller parts.
//
// If a diagnostic offers multiple fixes for the same problem, they
// are almost certain to conflict, so in this case you should define
// the expected output using a multi-section txtar file as described
// above.
func RunWithSuggestedFixes(t Testing, dir string, a *analysis.Analyzer, patterns ...string) []*Result {
	results := Run(t, dir, a, patterns...)

	// If the immediate caller of RunWithSuggestedFixes is in
	// x/tools, we apply stricter checks as required by gopls.
	inTools := false
	{
		var pcs [1]uintptr
		n := runtime.Callers(2, pcs[:]) // skip Callers and RunWithSuggestedFixes
		frames := runtime.CallersFrames(pcs[:n])
		fr, _ := frames.Next()
		// Use Function, not Func, which is nil if the caller was inlined.
		if strings.HasPrefix(fr.Function, "golang.org/x/tools/") {
			inTools = true
		}
	}

	generated := make(map[*token.File]bool)

	// Process each result (package) separately, matching up the suggested
	// fixes into a diff, which we will compare to the .golden file.  We have
	// to do this per-result in case a file appears in two packages, such as in
	// packages with tests, where mypkg/a.go will appear in both mypkg and
	// mypkg.test.  In that case, the analyzer may suggest the same set of
	// changes to a.go for each package.  If we merge all the results, those
	// changes get doubly applied, which will cause conflicts or mismatches.
	// Validating the results separately means as long as the two analyses
	// don't produce conflicting suggestions for a single file, everything
	// should match up.
	for _, result := range results {
		act := result.Action

		// Compute set of generated files.
		for _, file := range internal.ActionPass(act).Files {
			// Memoize, since there may be many actions
			// for the same package (list of files).
			tokFile := act.Package.Fset.File(file.Pos())
			if _, seen := generated[tokFile]; !seen {
				generated[tokFile] = ast.IsGenerated(file)
			}
		}

		// For each fix, split its edits by file and convert to diff form.
		var (
			// fixEdits: message -> fixes -> filename -> edits
			//
			// TODO(adonovan): this mapping assumes fix.Messages
			// are unique across analyzers, whereas they are only
			// unique within a given Diagnostic.
			fixEdits     = make(map[string][]map[string][]diff.Edit)
			allFilenames = make(map[string]bool)
		)
		for _, diag := range act.Diagnostics {
			// Fixes are validated upon creation in Pass.Report.
		fixloop:
			for _, fix := range diag.SuggestedFixes {
				// Assert that lazy fixes have a Category (#65578, #65087).
				if inTools && len(fix.TextEdits) == 0 && diag.Category == "" {
					t.Errorf("missing Diagnostic.Category for SuggestedFix without TextEdits (gopls requires the category for the name of the fix command)")
				}

				// Skip any fix that edits a generated file.
				for _, edit := range fix.TextEdits {
					file := act.Package.Fset.File(edit.Pos)
					if generated[file] {
						continue fixloop
					}
				}

				// Convert edits to diff form.
				// Group fixes by message and file.
				edits := make(map[string][]diff.Edit)
				for _, edit := range fix.TextEdits {
					file := act.Package.Fset.File(edit.Pos)
					allFilenames[file.Name()] = true
					edits[file.Name()] = append(edits[file.Name()], diff.Edit{
						Start: file.Offset(edit.Pos),
						End:   file.Offset(edit.End),
						New:   string(edit.NewText),
					})
				}
				fixEdits[fix.Message] = append(fixEdits[fix.Message], edits)
			}
		}

		merge := func(file, message string, x, y []diff.Edit) []diff.Edit {
			z, ok := diff.Merge(x, y)
			if !ok {
				t.Errorf("in file %s, conflict applying fix %q", file, message)
				return x // discard y
			}
			return z
		}

		// Because the checking is driven by original
		// filenames, there is no way to express that a fix
		// (e.g. extract declaration) creates a new file.
		for _, filename := range slices.Sorted(maps.Keys(allFilenames)) {
			// Read the original file.
			content, err := os.ReadFile(filename)
			if err != nil {
				t.Errorf("error reading %s: %v", filename, err)
				continue
			}

			// check checks that the accumulated edits applied
			// to the original content yield the wanted content.
			check := func(prefix string, accumulated []diff.Edit, want []byte) {
				if err := applyDiffsAndCompare(result.Pass.Pkg, filename, content, want, accumulated); err != nil {
					t.Errorf("%s: %s", prefix, err)
				}
			}

			// Read the golden file. It may have one of two forms:
			// (1) A txtar archive with one section per fix title,
			//     including all fixes of just that title.
			// (2) The expected output for file.Name after all (?) fixes are applied.
			//     This form requires that no diagnostic has multiple fixes.
			ar, err := txtar.ParseFile(filename + ".golden")
			if err != nil {
				t.Errorf("error reading %s.golden: %v", filename, err)
				continue
			}
			if len(ar.Files) > 0 {
				// Form #1: one archive section per kind of suggested fix.
				if len(ar.Comment) > 0 {
					// Disallow the combination of comment and archive sections.
					t.Errorf("%s.golden has leading comment; we don't know what to do with it", filename)
					continue
				}

				// Each archive section is named for a fix.Message.
				// Accumulate the parts of the fix that apply to the current file,
				// using a simple three-way merge, discarding conflicts,
				// then apply the merged edits and compare to the archive section.
				for _, section := range ar.Files {
					message, want := section.Name, section.Data
					var accumulated []diff.Edit
					for _, fix := range fixEdits[message] {
						accumulated = merge(filename, message, accumulated, fix[filename])
					}
					check(fmt.Sprintf("all fixes of message %q", message), accumulated, want)
				}

			} else {
				// Form #2: all suggested fixes are represented by a single file.
				want := ar.Comment
				var accumulated []diff.Edit
				for _, message := range slices.Sorted(maps.Keys(fixEdits)) {
					for _, fix := range fixEdits[message] {
						accumulated = merge(filename, message, accumulated, fix[filename])
					}
				}
				check("all fixes", accumulated, want)
			}
		}
	}

	return results
}

// applyDiffsAndCompare applies edits to original and compares the results against
// want after formatting both. fileName is use solely for error reporting.
func applyDiffsAndCompare(pkg *types.Package, filename string, original, want []byte, edits []diff.Edit) error {
	// Relativize filename, for tidier errors.
	if cwd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(cwd, filename); err == nil {
			filename = rel
		}
	}

	if len(edits) == 0 {
		return fmt.Errorf("%s: no edits", filename)
	}
	fixedBytes, err := diff.ApplyBytes(original, edits)
	if err != nil {
		return fmt.Errorf("%s: error applying fixes: %v (see possible explanations at RunWithSuggestedFixes)", filename, err)
	}
	fixed, err := driverutil.FormatSourceRemoveImports(pkg, fixedBytes)
	if err != nil {
		return fmt.Errorf("%s: error formatting resulting source: %v\n%s", filename, err, fixedBytes)
	}

	want, err = format.Source(want)
	if err != nil {
		return fmt.Errorf("%s.golden: error formatting golden file: %v\n%s", filename, err, fixed)
	}

	// Keep error reporting logic below consistent with
	// TestScript in ../internal/checker/fix_test.go!

	unified := func(xlabel, ylabel string, x, y []byte) string {
		x = append(slices.Clip(bytes.TrimSpace(x)), '\n')
		y = append(slices.Clip(bytes.TrimSpace(y)), '\n')
		return diff.Unified(xlabel, ylabel, string(x), string(y))
	}

	if diff := unified(filename+" (fixed)", filename+" (want)", fixed, want); diff != "" {
		return fmt.Errorf("unexpected %s content:\n"+
			"-- original --\n%s\n"+
			"-- fixed --\n%s\n"+
			"-- want --\n%s\n"+
			"-- diff original fixed --\n%s\n"+
			"-- diff fixed want --\n%s",
			filename,
			original,
			fixed,
			want,
			unified(filename+" (original)", filename+" (fixed)", original, fixed),
			diff)
	}
	return nil
}

// Run applies an analysis to the packages denoted by the "go list" patterns.
//
// It loads the packages from the specified
// directory using golang.org/x/tools/go/packages, runs the analysis on
// them, and checks that each analysis emits the expected diagnostics
// and facts specified by the contents of '// want ...' comments in the
// package's source files. It treats a comment of the form
// "//...// want..." or "/*...// want... */" as if it starts at 'want'.
//
// If the directory contains a go.mod file, Run treats it as the root of the
// Go module in which to work. Otherwise, Run treats it as the root of a
// GOPATH-style tree, with package contained in the src subdirectory.
//
// The effective Go version of each file (see [types.Info.FileVersions])
// is determined as it is by the go command: in module mode, by the "go"
// directive of the go.mod file; in GOPATH mode, by the version of the go
// command itself. In either case, a "//go:build go1.N" constraint may
// override the version of an individual file (and the go command omits
// files whose constraints it does not satisfy).
//
// Consequently, in GOPATH mode, the version of each file depends on the
// toolchain used to run the test. Tests of analyzers whose behavior
// depends on the Go version should state the version explicitly, using
// a go.mod file or a build constraint, so that the results do not vary
// across toolchains. A test of behavior that requires Go 1.N or later
// cannot be run by an older go command, and should be skipped.
//
// An expectation of a Diagnostic is specified by a string literal
// containing a regular expression that must match the diagnostic
// message. For example:
//
//	fmt.Printf("%s", 1) // want `cannot provide int 1 to %s`
//
// A diagnostic expectation may be followed by one or more related
// information expectations of the form '@anchor:"pattern"' or
// '@*:"pattern"', where pattern is a regular expression that must match
// the corresponding [analysis.RelatedInformation.Message]. An anchor
// refers to a line named by a '// anchor name' comment in any file of
// the package, where name matches [a-zA-Z_][a-zA-Z0-9_]*; anchor
// comments follow the same comment-finding rules as 'want' comments
// (and may precede '// want' in the same comment). The wildcard '*'
// matches any position, including positions outside the package.
// For example:
//
//	ctx, cancel := context.WithCancel(ctx) // anchor def
//	return                                 // want `context leak` @def:`defined here`
//
// If a diagnostic expectation includes any related information fields,
// they must match the diagnostic's entire [analysis.Diagnostic.Related]
// slice in order. Otherwise, related information is ignored.
//
// An expectation of a Fact associated with an object is specified by
// 'name:"pattern"', where name is the name of the object, which must be
// declared on the same line as the comment, and pattern is a regular
// expression that must match the string representation of the fact,
// fmt.Sprint(fact). For example:
//
//	func panicf(format string, args interface{}) { // want panicf:"printfWrapper"
//
// Package facts are specified by the name "package" and appear on
// line 1 of the first source file of the package.
//
// A single 'want' comment may contain a mixture of diagnostic and fact
// expectations, including multiple facts about the same object:
//
//	// want "diag" "diag2" x:"fact1" x:"fact2" y:"fact3"
//
// Unexpected diagnostics and facts, and unmatched expectations, are
// reported as errors to the Testing.
//
// Run also checks that each fact exported by the analyzer can be
// serialized, and that encoding twice in a row produces the same
// data. (A fact whose encode method returns [errors.ErrUnsupported]
// is exempt from these checks, but such analyzers cannot be used in
// most drivers, which analyze packages in separate processes.)
//
// Run reports an error to the Testing if loading or analysis failed.
// Run also returns a Result for each package for which analysis was
// attempted, even if unsuccessful. It is safe for a test to ignore all
// the results, but a test may use it to perform additional checks.
func Run(t Testing, dir string, a *analysis.Analyzer, patterns ...string) []*Result {
	if t, ok := t.(testing.TB); ok {
		testenv.NeedsGoPackages(t)
	}

	pkgs, err := loadPackages(dir, patterns...)
	if err != nil {
		t.Errorf("loading %s: %v", patterns, err)
		return nil
	}

	// Print parse and type errors to the test log.
	// (Do not print them to stderr, which would pollute
	// the log in cases where the tests pass.)
	if t, ok := t.(testing.TB); ok && !a.RunDespiteErrors {
		packages.Visit(pkgs, nil, func(pkg *packages.Package) {
			for _, err := range pkg.Errors {
				t.Log(err)
			}
		})
	}

	res, err := checker.Analyze([]*analysis.Analyzer{a}, pkgs, &checker.Options{SanityCheck: true})
	if err != nil {
		t.Errorf("Analyze: %v", err)
		return nil
	}

	var results []*Result
	for _, act := range res.Roots {
		if act.Err != nil {
			t.Errorf("error analyzing %s: %v", act, act.Err)
		} else {
			check(t, dir, act)
		}

		// Compute legacy map of facts relating to this package.
		facts := make(map[types.Object][]analysis.Fact)
		for _, objFact := range act.AllObjectFacts() {
			if obj := objFact.Object; obj.Pkg() == act.Package.Types {
				facts[obj] = append(facts[obj], objFact.Fact)
			}
		}
		for _, pkgFact := range act.AllPackageFacts() {
			if pkgFact.Package == act.Package.Types {
				facts[nil] = append(facts[nil], pkgFact.Fact)
			}
		}

		// Construct the legacy result.
		results = append(results, &Result{
			Pass:        internal.ActionPass(act), // may be nil
			Diagnostics: act.Diagnostics,
			Facts:       facts,
			Result:      act.Result,
			Err:         act.Err,
			Action:      act,
		})
	}
	return results
}

// A Result holds the result of applying an analyzer to a package.
//
// Facts contains only facts associated with the package and its objects.
//
// This internal type was inadvertently and regrettably exposed
// through a public type alias. It is essentially redundant with
// [checker.Action], but must be retained for compatibility. Clients may
// access the public fields of the Pass but must not invoke any of
// its "verbs", since the pass is already complete.
type Result struct {
	Action *checker.Action

	// legacy fields (do not use)
	Facts       map[types.Object][]analysis.Fact // nil key => package fact
	Pass        *analysis.Pass                   // nil => action not executed
	Diagnostics []analysis.Diagnostic            // see Action.Diagnostics
	Result      any                              // see Action.Result
	Err         error                            // see Action.Err
}

// loadPackages uses go/packages to load a specified packages (from source, with
// dependencies) from dir, which is the root of a GOPATH-style project tree.
// loadPackages returns an error if any package had an error, or the pattern
// matched no packages.
func loadPackages(dir string, patterns ...string) ([]*packages.Package, error) {
	env := []string{"GOPATH=" + dir, "GO111MODULE=off", "GOWORK=off"} // GOPATH mode

	// Undocumented module mode. Will be replaced by something better.
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		gowork := filepath.Join(dir, "go.work")
		if _, err := os.Stat(gowork); err != nil {
			gowork = "off"
		}

		env = []string{"GO111MODULE=on", "GOPROXY=off", "GOWORK=" + gowork} // module mode
	}

	// packages.Load loads the real standard library, not a minimal
	// fake version, which would be more efficient, especially if we
	// have many small tests that import, say, net/http.
	// However there is no easy way to make go/packages to consume
	// a list of packages we generate and then do the parsing and
	// typechecking, though this feature seems to be a recurring need.

	mode := packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
		packages.NeedTypes | packages.NeedTypesSizes | packages.NeedSyntax | packages.NeedTypesInfo |
		packages.NeedDeps | packages.NeedModule
	cfg := &packages.Config{
		Mode:  mode,
		Dir:   dir,
		Tests: true,
		Env:   append(os.Environ(), env...),
	}
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		return nil, err
	}

	// If any named package couldn't be loaded at all
	// (e.g. the Name field is unset), fail fast.
	for _, pkg := range pkgs {
		if pkg.Name == "" {
			return nil, fmt.Errorf("failed to load %q: Errors=%v",
				pkg.PkgPath, pkg.Errors)
		}
	}

	if len(pkgs) == 0 {
		return nil, fmt.Errorf("no packages matched %s", patterns)
	}
	return pkgs, nil
}

// check inspects an analysis pass on which the analysis has already
// been run, and verifies that all reported diagnostics and facts match
// specified by the contents of "// want ..." comments in the package's
// source files, which must have been parsed with comments enabled.
func check(t Testing, gopath string, act *checker.Action) {
	c := &expectationChecker{
		t:       t,
		gopath:  gopath,
		act:     act,
		want:    make(map[lineKey][]expectation),
		anchors: make(map[string]lineKey),
	}

	// Extract 'want' and 'anchor' comments from parsed Go files.
	for _, f := range act.Package.Syntax {
		for _, cgroup := range f.Comments {
			for _, comment := range cgroup.List {
				text := strings.TrimPrefix(comment.Text, "//")
				if text == comment.Text { // not a //-comment.
					text = strings.TrimPrefix(text, "/*")
					text = strings.TrimSuffix(text, "*/")
				}

				// It's tempting to compute the filename
				// once outside the loop, but it's
				// incorrect because it can change due
				// to //line directives.
				_, k := c.positionOf(comment.Pos())
				c.processComment(k.file, k.line, text)
			}
		}
	}

	// Extract 'want' and 'anchor' comments from non-Go files.
	// TODO(adonovan): we may need to handle //line directives.
	files := act.Package.OtherFiles

	// Hack: these analyzers need to extract expectations from
	// all configurations, so include the files are usually
	// ignored. (This was previously a hack in the respective
	// analyzers' tests.)
	switch act.Analyzer.Name {
	case "buildtag", "directive", "plusbuild":
		files = slices.Concat(files, act.Package.IgnoredFiles)
	}

	for _, filename := range files {
		data, err := os.ReadFile(filename)
		if err != nil {
			t.Errorf("can't read '// want' comments from %s: %v", filename, err)
			continue
		}
		filename := sanitize(gopath, filename)
		linenum := 0
		for line := range strings.SplitSeq(string(data), "\n") {
			linenum++
			if _, comment, ok := strings.Cut(line, "//"); ok {
				c.processComment(filename, linenum, comment)
			}
		}
	}

	c.checkUnknownAnchors()
	c.checkDiagnostics()

	// Check the facts match expectations.
	// We check only facts relating to the current package.
	//
	// We report errors in lexical order for determinism.
	// (It's only deterministic within each file, not across files,
	// because go/packages does not guarantee file.Pos is ascending
	// across the files of a single compilation unit.)

	// package facts: reported at start of first file
	for _, pkgFact := range act.AllPackageFacts() {
		if pkgFact.Package == act.Package.Types {
			posn := act.Package.Fset.Position(act.Package.Syntax[0].Pos())
			posn.Line, posn.Column = 1, 1
			c.checkFact(posn, "package", fmt.Sprint(pkgFact))
		}
	}

	// object facts: reported at line of object declaration
	objFacts := act.AllObjectFacts()
	sort.Slice(objFacts, func(i, j int) bool {
		return objFacts[i].Object.Pos() < objFacts[j].Object.Pos()
	})
	for _, objFact := range objFacts {
		if obj := objFact.Object; obj.Pkg() == act.Package.Types {
			posn := act.Package.Fset.Position(obj.Pos())
			c.checkFact(posn, obj.Name(), fmt.Sprint(objFact.Fact))
		}
	}

	// Reject surplus expectations.
	//
	// Sometimes an Analyzer reports two similar diagnostics on a
	// line with only one expectation. The reader may be confused by
	// the error message.
	// TODO(adonovan): print a better error:
	// "got 2 diagnostics here; each one needs its own expectation".
	var surplus []string
	for key, expects := range c.want {
		for _, exp := range expects {
			err := fmt.Sprintf("%s:%d: no %s was reported matching %#q", key.file, key.line, exp.kind, exp.rx)
			surplus = append(surplus, err)
		}
	}
	sort.Strings(surplus)
	for _, err := range surplus {
		t.Errorf("%s", err)
	}
}

type lineKey struct {
	file string
	line int
}

type expectationChecker struct {
	t       Testing
	gopath  string
	act     *checker.Action
	want    map[lineKey][]expectation
	anchors map[string]lineKey
}

func (c *expectationChecker) positionOf(pos token.Pos) (token.Position, lineKey) {
	posn := c.act.Package.Fset.Position(pos)
	posn.Filename = sanitize(c.gopath, posn.Filename)
	return posn, lineKey{posn.Filename, posn.Line}
}

// processComment extracts 'want' and 'anchor' directives from a comment's
// text (with its outer "//" or "/* ... */" delimiters already removed).
func (c *expectationChecker) processComment(filename string, linenum int, text string) {
	// Hack: treat a comment of the form "//...// want..."
	// or "/*...// want... */" as if it starts at 'want'.
	// This allows us to add comments on comments,
	// as required when testing the buildtag analyzer.
	// If an anchor precedes "// want" in the same comment
	// (e.g. "// anchor a // want ..."), process it too.
	if i := strings.Index(text, "// want"); i >= 0 {
		c.processAnchor(filename, linenum, text[:i])
		text = text[i+len("// "):]
	}
	text = strings.TrimSpace(text)

	// Any comment starting with "want" is treated
	// as an expectation, even without following whitespace.
	if rest, ok := strings.CutPrefix(text, "want"); ok {
		lineDelta, expects, err := parseExpectations(rest)
		if err != nil {
			c.t.Errorf("%s:%d: in 'want' comment: %s", filename, linenum, err)
			return
		}
		if expects != nil {
			for i := range expects {
				expects[i].commentLine = linenum
			}
			c.want[lineKey{filename, linenum + lineDelta}] = expects
		}
		return
	}

	c.processAnchor(filename, linenum, text)
}

func (c *expectationChecker) processAnchor(filename string, linenum int, text string) {
	rest, ok := cutAnchorPrefix(text)
	if !ok {
		return
	}
	name, err := parseAnchor(rest)
	if err != nil {
		c.t.Errorf("%s:%d: in 'anchor' comment: %s", filename, linenum, err)
		return
	}
	if prev, dup := c.anchors[name]; dup {
		c.t.Errorf("%s:%d: duplicate anchor %q (already defined at %s:%d)",
			filename, linenum, name, prev.file, prev.line)
		return
	}
	c.anchors[name] = lineKey{filename, linenum}
}

func (c *expectationChecker) checkUnknownAnchors() {
	var unknown []string
	for k, expects := range c.want {
		for _, exp := range expects {
			for _, rel := range exp.related {
				if rel.anchor == "*" {
					continue
				}
				if _, ok := c.anchors[rel.anchor]; !ok {
					unknown = append(unknown,
						fmt.Sprintf("%s:%d: unknown anchor %q", k.file, exp.commentLine, rel.anchor))
				}
			}
		}
	}
	slices.Sort(unknown)
	for _, msg := range slices.Compact(unknown) {
		c.t.Errorf("%s", msg)
	}
}

func (c *expectationChecker) checkDiagnostics() {
	// Match exact (message + related) expectations first so multiple
	// diagnostics on the same line do not steal each other's expectations.
	var unmatched []analysis.Diagnostic
	for _, diag := range c.act.Diagnostics {
		// TODO(matloob): Support ranges in analysistest.
		_, k := c.positionOf(diag.Pos)
		if !c.matchDiagnostic(k, diag) {
			unmatched = append(unmatched, diag)
		}
	}
	for _, diag := range unmatched {
		c.reportUnmatchedDiagnostic(diag)
	}
}

// matchDiagnostic tries to match diag against an expectation at k, preferring
// expectations with related constraints over unconstrained ones.
func (c *expectationChecker) matchDiagnostic(k lineKey, diag analysis.Diagnostic) bool {
	expects := c.want[k]
	fallback := -1
	for i, exp := range expects {
		if exp.kind != kindDiagnostic || !exp.rx.MatchString(diag.Message) {
			continue
		}
		if len(exp.related) == 0 {
			if fallback < 0 {
				fallback = i
			}
			continue
		}
		if ok, _ := c.matchRelated(diag.Related, exp.related); ok {
			c.want[k] = slices.Delete(expects, i, i+1)
			return true
		}
	}
	if fallback >= 0 {
		c.want[k] = slices.Delete(expects, fallback, fallback+1)
		return true
	}
	return false
}

func (c *expectationChecker) reportUnmatchedDiagnostic(diag analysis.Diagnostic) {
	posn, k := c.positionOf(diag.Pos)
	expects := c.want[k]

	var patterns []string
	for i, exp := range expects {
		if exp.kind != kindDiagnostic {
			continue
		}
		if exp.rx.MatchString(diag.Message) {
			c.want[k] = slices.Delete(expects, i, i+1)
			_, errs := c.matchRelated(diag.Related, exp.related)
			for _, msg := range errs {
				c.t.Errorf("%v: diagnostic %q: %s", posn, diag.Message, msg)
			}
			return
		}
		patterns = append(patterns, fmt.Sprintf("%#q", exp.rx))
	}
	c.reportUnmatched(posn, kindDiagnostic, diag.Message, patterns)
}

func (c *expectationChecker) reportUnmatched(posn token.Position, kind expectationKind, message string, patterns []string) {
	if len(patterns) == 0 {
		c.t.Errorf("%v: unexpected %s: %v", posn, kind, message)
		return
	}
	c.t.Errorf("%v: %s %q does not match pattern %s",
		posn, kind, message, strings.Join(patterns, " or "))
}

// matchRelated checks whether got matches want in order. When ok is false,
// errs lists the mismatches (omitting unknown anchors already reported by
// checkUnknownAnchors).
func (c *expectationChecker) matchRelated(got []analysis.RelatedInformation, want []relatedExpectation) (ok bool, errs []string) {
	if len(got) != len(want) {
		return false, []string{fmt.Sprintf("got %d related information entries, want %d", len(got), len(want))}
	}
	ok = true
	for i, relExp := range want {
		rel := got[i]
		if posOK, msg := c.checkRelatedPos(i, rel.Pos, relExp.anchor); !posOK {
			ok = false
			if msg != "" {
				errs = append(errs, msg)
			}
		}
		if !relExp.rx.MatchString(rel.Message) {
			ok = false
			errs = append(errs, fmt.Sprintf("related information[%d] %q does not match pattern %#q",
				i, rel.Message, relExp.rx))
		}
	}
	return ok, errs
}

func (c *expectationChecker) checkRelatedPos(i int, pos token.Pos, anchor string) (ok bool, mismatch string) {
	if anchor == "*" {
		return true, ""
	}
	wantPos, defined := c.anchors[anchor]
	if !defined {
		return false, "" // already reported by checkUnknownAnchors
	}
	relPosn, relKey := c.positionOf(pos)
	if relKey == wantPos {
		return true, ""
	}
	return false, fmt.Sprintf("related information[%d] at %v does not match anchor %q (%s:%d)",
		i, relPosn, anchor, wantPos.file, wantPos.line)
}

func (c *expectationChecker) checkFact(posn token.Position, name, message string) {
	posn.Filename = sanitize(c.gopath, posn.Filename)
	k := lineKey{posn.Filename, posn.Line}
	expects := c.want[k]
	var patterns []string
	for i, exp := range expects {
		if exp.kind == kindFact && exp.name == name {
			if exp.rx.MatchString(message) {
				c.want[k] = slices.Delete(expects, i, i+1)
				return
			}
			patterns = append(patterns, fmt.Sprintf("%#q", exp.rx))
		}
	}
	c.reportUnmatched(posn, kindFact, message, patterns)
}

type expectationKind string

const (
	kindDiagnostic expectationKind = "diagnostic"
	kindFact       expectationKind = "fact"
)

type relatedExpectation struct {
	anchor string // anchor name or "*"
	rx     *regexp.Regexp
}

type expectation struct {
	kind        expectationKind
	name        string // name of object to which fact belongs, or "package" (kindFact only)
	rx          *regexp.Regexp
	related     []relatedExpectation // kindDiagnostic only
	commentLine int                  // line of the "// want" comment
}

func (ex expectation) String() string {
	return fmt.Sprintf("%s %s:%q", ex.kind, ex.name, ex.rx) // for debugging
}

var anchorNameRx = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// cutAnchorPrefix finds an "anchor" directive in text (either at the start
// or after "// ") and returns the remainder after "anchor".
func cutAnchorPrefix(text string) (string, bool) {
	for {
		if rest, ok := cutDirectiveWord(strings.TrimSpace(text), "anchor"); ok {
			return rest, true
		}
		_, after, ok := strings.Cut(text, "// ")
		if !ok {
			return "", false
		}
		text = after
	}
}

// cutDirectiveWord strips word from the start of s if followed by EOF or a
// non-identifier rune (so ordinary comments like "// anchored ..." are ignored).
func cutDirectiveWord(s, word string) (string, bool) {
	rest, ok := strings.CutPrefix(s, word)
	if !ok {
		return "", false
	}
	if r, _ := utf8.DecodeRuneInString(rest); unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
		return "", false
	}
	return rest, true
}

func newExpectationScanner(text string, scanErr *string) *scanner.Scanner {
	sc := new(scanner.Scanner).Init(strings.NewReader(text))
	sc.Error = func(s *scanner.Scanner, msg string) {
		*scanErr = msg // e.g. bad string escape
	}
	sc.Mode = scanner.ScanIdents | scanner.ScanStrings | scanner.ScanRawStrings | scanner.ScanInts
	return sc
}

// parseAnchor parses the content of a "// anchor <name>" comment (after "anchor").
func parseAnchor(text string) (string, error) {
	var scanErr string
	sc := newExpectationScanner(text, &scanErr)

	tok := sc.Scan()
	if scanErr != "" {
		return "", fmt.Errorf("%s", scanErr)
	}
	if tok != scanner.Ident {
		return "", fmt.Errorf("got %s, want anchor name", scanner.TokenString(tok))
	}
	name := sc.TokenText()
	if !anchorNameRx.MatchString(name) {
		return "", fmt.Errorf("invalid anchor name %q", name)
	}
	if tok := sc.Scan(); tok != scanner.EOF {
		if scanErr != "" {
			return "", fmt.Errorf("%s", scanErr)
		}
		return "", fmt.Errorf("unexpected %q", sc.TokenText())
	}
	return name, nil
}

// parseExpectations parses the content of a "// want ..." comment
// and returns the expectations, a mixture of diagnostics ("rx" with
// optional @anchor:"rx" related expectations) and facts (name:"rx").
func parseExpectations(text string) (lineDelta int, expects []expectation, err error) {
	var scanErr string
	sc := newExpectationScanner(text, &scanErr)

	scanRegexp := func(tok rune) (*regexp.Regexp, error) {
		if tok != scanner.String && tok != scanner.RawString {
			return nil, fmt.Errorf("got %s, want regular expression",
				scanner.TokenString(tok))
		}
		pattern, _ := strconv.Unquote(sc.TokenText()) // can't fail
		return regexp.Compile(pattern)
	}

	for {
		tok := sc.Scan()
		switch tok {
		case '+':
			tok = sc.Scan()
			if tok != scanner.Int {
				return 0, nil, fmt.Errorf("got +%s, want +Int", scanner.TokenString(tok))
			}
			lineDelta, _ = strconv.Atoi(sc.TokenText())
		case scanner.String, scanner.RawString:
			rx, err := scanRegexp(tok)
			if err != nil {
				return 0, nil, err
			}
			expects = append(expects, expectation{kind: kindDiagnostic, rx: rx})

		case '@':
			if len(expects) == 0 || expects[len(expects)-1].kind != kindDiagnostic {
				return 0, nil, fmt.Errorf("related information expectation must follow a diagnostic expectation")
			}
			tok = sc.Scan()
			var anchor string
			switch tok {
			case '*':
				anchor = "*"
			case scanner.Ident:
				anchor = sc.TokenText()
				if !anchorNameRx.MatchString(anchor) {
					return 0, nil, fmt.Errorf("invalid anchor name %q", anchor)
				}
			default:
				return 0, nil, fmt.Errorf("got %s after '@', want anchor name or '*'",
					scanner.TokenString(tok))
			}
			tok = sc.Scan()
			if tok != ':' {
				return 0, nil, fmt.Errorf("got %s after @%s, want ':'",
					scanner.TokenString(tok), anchor)
			}
			tok = sc.Scan()
			rx, err := scanRegexp(tok)
			if err != nil {
				return 0, nil, err
			}
			last := &expects[len(expects)-1]
			last.related = append(last.related, relatedExpectation{anchor: anchor, rx: rx})

		case scanner.Ident:
			name := sc.TokenText()
			tok = sc.Scan()
			if tok != ':' {
				return 0, nil, fmt.Errorf("got %s after %s, want ':'",
					scanner.TokenString(tok), name)
			}
			tok = sc.Scan()
			rx, err := scanRegexp(tok)
			if err != nil {
				return 0, nil, err
			}
			expects = append(expects, expectation{kind: kindFact, name: name, rx: rx})

		case scanner.EOF:
			if scanErr != "" {
				return 0, nil, fmt.Errorf("%s", scanErr)
			}
			return lineDelta, expects, nil

		default:
			return 0, nil, fmt.Errorf("unexpected %s", scanner.TokenString(tok))
		}
	}
}

// sanitize removes the GOPATH portion of the filename,
// typically a gnarly /tmp directory, and returns the rest.
func sanitize(gopath, filename string) string {
	prefix := gopath + string(os.PathSeparator) + "src" + string(os.PathSeparator)
	return filepath.ToSlash(strings.TrimPrefix(filename, prefix))
}
