// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package golang

import (
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/gopls/internal/cache"
	"golang.org/x/tools/gopls/internal/cache/parsego"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/settings"
	"golang.org/x/tools/gopls/internal/util/bug"
	"golang.org/x/tools/internal/testenv"
)

func TestHasParseError(t *testing.T) {
	const src = "package p\nfunc good() {\n\tx := 1\n\t_ = x\n}\nfunc broken() {\n\ty := +\n}\nfunc badTok() {\n\treturn 1 2\n}\n"
	fset := token.NewFileSet()
	pgf, err := parsego.Parse(t.Context(), fset, "file:///p.go", []byte(src), parsego.Full, false)
	if err != nil {
		t.Fatal(err)
	}
	posOf := func(sub string) token.Pos {
		idx := strings.Index(src, sub)
		if idx < 0 {
			t.Fatalf("substring %q not found", sub)
		}
		return pgf.File.FileStart + token.Pos(idx)
	}

	// Inside a clean declaration: false.
	goodPos := posOf("x := 1")
	if hasParseError(pgf, goodPos, goodPos) {
		t.Errorf("hasParseError(good) = true, want false")
	}

	// Selection spanning good() with leading/trailing newline ending right before broken(): false.
	goodSpanStart := posOf("\nfunc good()")
	goodSpanEnd := posOf("func broken()")
	if hasParseError(pgf, goodSpanStart, goodSpanEnd) {
		t.Errorf("hasParseError(good span with newline) = true, want false")
	}

	// Selection spanning from good() into the header of broken() (before the syntax error): true.
	crossEnd := posOf("broken()") + token.Pos(len("broken"))
	if !hasParseError(pgf, goodPos, crossEnd) {
		t.Errorf("hasParseError(good..broken header) = false, want true")
	}

	// Inside a declaration with a BadExpr: true.
	brokenPos := posOf("y :=")
	if !hasParseError(pgf, brokenPos, brokenPos) {
		t.Errorf("hasParseError(broken) = false, want true")
	}

	// Inside a declaration with a scanner/parser error in pgf.ParseErr but no Bad* node: true.
	badTokPos := posOf("return 1 2")
	if !hasParseError(pgf, badTokPos, badTokPos) {
		t.Errorf("hasParseError(badTok) = false, want true")
	}

	// Truncated declaration at EOF: true.
	const truncSrc = "package p\nfunc trunc() {\n\ty := +\n"
	truncPGF, err := parsego.Parse(t.Context(), token.NewFileSet(), "file:///trunc.go", []byte(truncSrc), parsego.Full, false)
	if err != nil {
		t.Fatal(err)
	}
	truncPos := truncPGF.File.FileStart + token.Pos(strings.Index(truncSrc, "y :="))
	if !hasParseError(truncPGF, truncPos, truncPos) {
		t.Errorf("hasParseError(truncated decl at EOF) = false, want true")
	}

	// When parsego.Parse fixes the source during recovery, pgf.Src and pgf.Mapper
	// no longer match the real buffer, so even a clean declaration returns true.
	const fixedSrc = "package p\nfunc broken() {\n\tx.\n}\nfunc good() {\n\ty := 1\n\t_ = y\n}\n"
	fixedPGF, _ := parsego.Parse(t.Context(), token.NewFileSet(), "file:///fixed.go", []byte(fixedSrc), parsego.Full, false)
	if !fixedPGF.Fixed() {
		t.Fatalf("expected fixedPGF.Fixed() == true for dangling selector")
	}
	yIdx := strings.Index(string(fixedPGF.Src), "y := 1")
	yPos := fixedPGF.File.FileStart + token.Pos(yIdx)
	if !hasParseError(fixedPGF, yPos, yPos) {
		t.Errorf("hasParseError(fixed file, clean decl) = false, want true")
	}
}

type noopWeb struct{}

func (noopWeb) PkgURL(string, PackagePath, string) protocol.URI { return "" }
func (noopWeb) SrcURL(string, int, int) protocol.URI            { return "" }

func TestMalformedPackageFeatures(t *testing.T) {
	testenv.NeedsExec(t)
	t.Setenv("GOPACKAGESDRIVER", "off")
	prevPanicOnBugs := bug.PanicOnBugs
	bug.PanicOnBugs = true
	t.Cleanup(func() { bug.PanicOnBugs = prevPanicOnBugs })

	const src = `package p

import "fmt"

var Conflict = func() {
	_ = fmt.NonExistent
}

func Conflict() {}

var BadType = 1

type BadType struct{}

func (BadType) NewBadType() BadType { return BadType{} }

type FieldMethodConflict struct {
	M int
}

func (FieldMethodConflict) M() {}

func Bodyless(x [1 + 2]int)

type Phantom struct {
	F,
}
`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/p\ngo 1.18\n"), 0666); err != nil {
		t.Fatal(err)
	}
	pPath := filepath.Join(dir, "p.go")
	if err := os.WriteFile(pPath, []byte(src), 0666); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	rootURI := protocol.URIFromPath(dir)
	pURI := protocol.URIFromPath(pPath)
	opts := settings.DefaultOptions()
	env, err := cache.FetchGoEnv(ctx, rootURI, opts)
	if err != nil {
		t.Fatal(err)
	}
	session := cache.NewSession(ctx, cache.New(nil))
	defer session.Shutdown(ctx)
	_, snapshot, release, err := session.NewView(ctx, &cache.Folder{
		Dir:     rootURI,
		Name:    "p",
		Options: opts,
		Env:     *env,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	pkg, pgf, err := NarrowestPackageForFile(ctx, snapshot, pURI)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := PackageDocHTML("", pkg, noopWeb{}); err != nil {
		t.Errorf("PackageDocHTML failed: %v", err)
	}

	_ = FreeSymbolsHTML("", pkg, pgf, pgf.File.FileStart, pgf.File.FileEnd, noopWeb{})

	// Exercise implementation queries on a duplicate *ast.FuncDecl whose Name
	// has no entry in TypesInfo.Defs (func Conflict() {}).
	for _, decl := range pgf.File.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "Conflict" {
			if pkg.TypesInfo().Defs[fn.Name] != nil {
				t.Fatalf("expected nil Defs entry for duplicate func Conflict")
			}
			cur, ok := pgf.Cursor().FindByPos(fn.Pos(), fn.Pos())
			if !ok {
				t.Fatalf("FindByPos(func Conflict) failed")
			}
			if _, err := implFuncs(pkg, cur, fn.Pos(), fn.Pos()); err != errNotHandled {
				t.Errorf("implFuncs(duplicate func Conflict) err = %v, want errNotHandled", err)
			}
		}
	}
	if _, err := funcDefs(pkg, types.NewSignatureType(nil, nil, nil, nil, nil, false)); err != nil {
		t.Errorf("funcDefs failed: %v", err)
	}

	// Exercise extractVariable on a bodyless FuncDecl (nil Body).
	foundBodyless := false
	for _, decl := range pgf.File.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "Bodyless" {
			foundBodyless = true
			if fn.Body != nil {
				t.Fatalf("expected nil Body for func Bodyless")
			}
			arr := fn.Type.Params.List[0].Type.(*ast.ArrayType)
			if _, fix, err := extractVariable(pkg, pgf, arr.Len.Pos(), arr.Len.End(), false); err != nil || fix == nil {
				t.Errorf("extractVariable(bodyless FuncDecl) = (%v, %v), want non-nil fix and nil err", fix, err)
			}
		}
	}
	if !foundBodyless {
		t.Fatal("func Bodyless not found in parsed file")
	}
}
