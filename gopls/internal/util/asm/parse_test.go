// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package asm_test

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/util/asm"
	"golang.org/x/tools/internal/testenv"
)

// TestIdents checks that (likely) identifiers are extracted in the expected places.
func TestIdents(t *testing.T) {
	src := []byte(`
// This is a nonsense file containing a variety of syntax.

#include "foo.h"
#ifdef MACRO
DATA hello<>+0x00(SB)/64, $"Hello"
GLOBL hello<(SB), RODATA, $64
#endif

TEXT mypkg·f(SB),NOSPLIT,$0
	MOVD	R1, 16(RSP) // another comment
	MOVD	$otherpkg·data(SB), R2
	JMP	label
label:
	BL	·g(SB)

TEXT ·g(SB),NOSPLIT,$0
	MOVD	$runtime·g0(SB), g
	MOVD	R0, g_stackguard0(g)
	MOVD	R0, (g_stack+stack_lo)(g)
`[1:])
	const filename = "asm.s"
	m := protocol.NewMapper(protocol.URIFromPath(filename), src)
	file := asm.Parse(protocol.URIFromPath(filename), src)

	want := `
asm.s:5:6-11:	data "hello"
asm.s:6:7-12:	global "hello"
asm.s:9:6-13:	text "mypkg.f"
asm.s:11:8-21:	ref "otherpkg.data"
asm.s:12:6-11:	ref "label"
asm.s:13:1-6:	label "label"
asm.s:14:5-7:	ref ".g"
asm.s:16:6-8:	text ".g"
asm.s:17:8-18:	ref "runtime.g0"
asm.s:17:25-26:	ref "g"
asm.s:18:11-24:	ref "g_stackguard0"
asm.s:19:12-19:	ref "g_stack"
asm.s:19:20-28:	ref "stack_lo"
`[1:]
	var buf bytes.Buffer
	for _, id := range file.Idents {
		line, col := m.OffsetLineCol8(id.Offset)
		_, endCol := m.OffsetLineCol8(id.Offset + len(id.Name))
		fmt.Fprintf(&buf, "%s:%d:%d-%d:\t%s %q\n", filename, line, col, endCol, id.Kind, id.Name)
	}
	got := buf.String()
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s\ndiff:\n%s", got, want, cmp.Diff(want, got))
	}
}

// TestLineEndings checks that identifier and function offsets refer to the
// original content, regardless of whether lines end in LF or CRLF.
func TestLineEndings(t *testing.T) {
	const source = `TEXT ·foo(SB)
	CALL ·bar(SB)
// Padding lines make the CRLF drift exceed the column of the next TEXT symbol.
// padding
// padding
// padding
// padding
// padding
TEXT ·baz(SB)
	CALL ·foo(SB)
`
	wantIdents := []string{"·foo", "·bar", "·baz", "·foo"}

	for _, test := range []struct {
		name    string
		newline string
	}{
		{"LF", "\n"},
		{"CRLF", "\r\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			content := []byte(strings.ReplaceAll(source, "\n", test.newline))
			file := asm.Parse(protocol.URIFromPath("asm.s"), content)
			indexOf := func(s string) int {
				t.Helper()
				index := bytes.Index(content, []byte(s))
				if index < 0 {
					t.Fatalf("%q not found", s)
				}
				return index
			}

			if got, want := len(file.Idents), len(wantIdents); got != want {
				t.Fatalf("Parse returned %d identifiers, want %d", got, want)
			}

			for i, id := range file.Idents {
				if got, want := string(content[id.Offset:id.End()]), wantIdents[i]; got != want {
					t.Errorf("identifier %d: content at offset is %q, want %q", i, got, want)
				}
			}

			firstFuncStart := indexOf("TEXT ·foo")
			refInFirstFunc := indexOf("CALL ·bar")
			secondFuncStart := indexOf("TEXT ·baz")
			refInSecondFunc := indexOf("CALL ·foo")

			if start, end := file.FunctionRange(refInFirstFunc); start != firstFuncStart || end != secondFuncStart {
				t.Errorf("FunctionRange(·foo) = (%d, %d), want (%d, %d)",
					start, end, firstFuncStart, secondFuncStart)
			}
			if start, end := file.FunctionRange(refInSecondFunc); start != secondFuncStart || end != len(content) {
				t.Errorf("FunctionRange(·baz) = (%d, %d), want (%d, %d)",
					start, end, secondFuncStart, len(content))
			}
		})
	}
}

func TestIdentProperties(t *testing.T) {
	src := []byte(`
TEXT ·f(SB), $0-0
loop:
	JMP loop
	CALL loop(SB)
	MOVQ $table<>(SB), AX
DATA table<>+0(SB)/8, $1
GLOBL table<>(SB), RODATA, $8
DATA ·global+0(SB)/8, $1
DATA T+0(SB)/8, $1
spin: JMP spin
MOVQ foo<>bar(SB), AX
`[1:])
	file := asm.Parse(protocol.URIFromPath("asm.s"), src)

	type ident struct {
		Name  string
		Kind  asm.Kind
		Local bool
		Bare  bool
	}
	var got []ident
	for _, id := range file.Idents {
		got = append(got, ident{
			Name:  id.Name,
			Kind:  id.Kind,
			Local: id.Local,
			Bare:  id.Bare,
		})
	}
	want := []ident{
		{Name: ".f", Kind: asm.Text},
		{Name: "loop", Kind: asm.Label},
		{Name: "loop", Kind: asm.Ref, Bare: true},
		{Name: "loop", Kind: asm.Ref},
		{Name: "table", Kind: asm.Ref, Local: true},
		{Name: "table", Kind: asm.Data, Local: true},
		{Name: "table", Kind: asm.Global, Local: true},
		{Name: ".global", Kind: asm.Data},
		{Name: "T", Kind: asm.Data},
		{Name: "spin", Kind: asm.Label},
		{Name: "spin", Kind: asm.Ref, Bare: true},
		{Name: "foo", Kind: asm.Ref},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("identifier properties mismatch (-want +got):\n%s", diff)
	}
}

// TestDataPlusOffset checks that a DATA symbol with a +offset is located
// at the symbol, not at an earlier occurrence of its shortened name
// (e.g. the "T" inside "DATA").
func TestDataPlusOffset(t *testing.T) {
	src := []byte("DATA T+0(SB)/8, $1\n")
	file := asm.Parse(protocol.URIFromPath("asm.s"), src)
	want := []asm.Ident{
		{Name: "T", Offset: 5, OrigLen: 1, Kind: asm.Data},
	}
	if diff := cmp.Diff(want, file.Idents); diff != "" {
		t.Errorf("idents mismatch (-want +got):\n%s", diff)
	}
}

func TestBlockComments(t *testing.T) {
	src := []byte(`
/* Load next early */
/*
 * CALL ·ignored(SB)
 * TEXT ·ignoredFunc(SB), $0-0
 */
TEXT ·real(SB), $0-0
	MOVQ /* ·mid(SB) */ ·target(SB), AX
	DATA ·str+0(SB)/8, $"/* not a comment */"
	/* unterminated block comment CALL ·eof(SB)
`[1:])
	file := asm.Parse(protocol.URIFromPath("asm.s"), src)

	type simpleIdent struct {
		Name string
		Kind asm.Kind
	}
	var got []simpleIdent
	for _, id := range file.Idents {
		got = append(got, simpleIdent{id.Name, id.Kind})
	}
	want := []simpleIdent{
		{".real", asm.Text},
		{".target", asm.Ref},
		{".str", asm.Data},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("block comments mismatch (-want +got):\n%s", diff)
	}
	for _, id := range file.Idents {
		if gotText := string(src[id.Offset:id.End()]); !strings.Contains(gotText, "·") {
			t.Errorf("unexpected raw slice %q for %+v", gotText, id)
		}
	}
}

func TestSemicolonAndLabels(t *testing.T) {
	src := []byte(`
TEXT ·f(SB), $0-0
	BYTE $0xB3; CALL ·helper(SB); JMP done
l1: l2: MOVW.P 4(R2), R6; JMP l1
DATA ·a+0(SB)/8, $1; GLOBL ·a(SB), RODATA, $8
done:`[1:]) // intentionally no trailing newline
	file := asm.Parse(protocol.URIFromPath("asm.s"), src)

	type simpleIdent struct {
		Name string
		Kind asm.Kind
		Bare bool
	}
	var got []simpleIdent
	for _, id := range file.Idents {
		got = append(got, simpleIdent{id.Name, id.Kind, id.Bare})
	}
	want := []simpleIdent{
		{".f", asm.Text, false},
		{".helper", asm.Ref, false},
		{"done", asm.Ref, true},
		{"l1", asm.Label, false},
		{"l2", asm.Label, false},
		{"l1", asm.Ref, true},
		{".a", asm.Data, false},
		{".a", asm.Global, false},
		{"done", asm.Label, false},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("semicolon/label mismatch (-want +got):\n%s", diff)
	}
}

func TestPreprocessorAndContinuations(t *testing.T) {
	src := []byte(`
#include "textflag.h"
#define QR(a, b, c, d) VADD a, b, c
#define CALLFN(NAME) \
	TEXT NAME(SB), $0-0; \
	/* CALL ·commented(SB) */ \
	CALL ·macroSym(SB); \
	PSHUFB ·rol16<>(SB), X0
#ifdef GOARCH_amd64
TEXT ·kept(SB), $0-0
beforeMacro:
#define INLINE_CALL CALL ·afterLabel(SB)
	CALL \
		·continued(SB)
	RET
#endif
`[1:])
	file := asm.Parse(protocol.URIFromPath("asm.s"), src)

	type simpleIdent struct {
		Name  string
		Kind  asm.Kind
		Local bool
	}
	var got []simpleIdent
	for _, id := range file.Idents {
		got = append(got, simpleIdent{id.Name, id.Kind, id.Local})
	}
	want := []simpleIdent{
		{".macroSym", asm.Ref, false},
		{".rol16", asm.Ref, true},
		{".kept", asm.Text, false},
		{"beforeMacro", asm.Label, false},
		{".afterLabel", asm.Ref, false},
		{".continued", asm.Ref, false},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("preprocessor/continuation mismatch (-want +got):\n%s", diff)
	}
	checkInvariants(t, src, file)

	// Verify CRLF backslash continuations work identically.
	crlfSrc := bytes.ReplaceAll(src, []byte("\n"), []byte("\r\n"))
	crlfFile := asm.Parse(protocol.URIFromPath("asm_crlf.s"), crlfSrc)
	var gotCRLF []simpleIdent
	for _, id := range crlfFile.Idents {
		gotCRLF = append(gotCRLF, simpleIdent{id.Name, id.Kind, id.Local})
	}
	if diff := cmp.Diff(want, gotCRLF); diff != "" {
		t.Errorf("CRLF preprocessor/continuation mismatch (-want +got):\n%s", diff)
	}
	checkInvariants(t, crlfSrc, crlfFile)
}

func TestStringsAndCompoundOffsets(t *testing.T) {
	src := []byte((`
TEXT ·f(SB), $0-0
	DATA ·msg+0(SB)/8, $"CALL ·fake(SB) // not code"
	DATA ·raw+0(SB)/8, ` + "`CALL ·rawFake(SB)`" + `
	DATA ·tab+0(SB)/8, $·handler(SB)
	MOVQ $0b1010, AX
	MOVQ $0o77, BX
	MOVQ $0x1.fp+2, CX
	MOVQ $1.5e-3, DX
	MOVW R1<<2, R0
	MOVW R1>>2, R0
	MOVW R1->2, R0
	MOVW R1@>2, R0
	MOVQ (g_sched+gobuf_sp)(R10), SP
	CMPB internal∕cpu·X86+const_offsetX86HasAVX2(SB), $1
	MOVQ $(const_a+const_b), AX
	CALL ·ADD(SB)
	MOVQ T<>(SB), AX
	MOVW.:
	DISPATCH(runtime·call16, 16)
	ROUND1(Ra, Rb, Rc, Rd, Re)
	RET
`)[1:])
	file := asm.Parse(protocol.URIFromPath("asm.s"), src)

	type simpleIdent struct {
		Name  string
		Kind  asm.Kind
		Local bool
	}
	var got []simpleIdent
	for _, id := range file.Idents {
		got = append(got, simpleIdent{id.Name, id.Kind, id.Local})
	}
	want := []simpleIdent{
		{".f", asm.Text, false},
		{".msg", asm.Data, false},
		{".raw", asm.Data, false},
		{".tab", asm.Data, false},
		{".handler", asm.Ref, false},
		{"g_sched", asm.Ref, false},
		{"gobuf_sp", asm.Ref, false},
		{"internal/cpu.X86", asm.Ref, false},
		{"const_offsetX86HasAVX2", asm.Ref, false},
		{"const_a", asm.Ref, false},
		{"const_b", asm.Ref, false},
		{".ADD", asm.Ref, false},
		{"T", asm.Ref, true},
		{"runtime.call16", asm.Ref, false},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("strings/compound offsets mismatch (-want +got):\n%s", diff)
	}
}

// checkInvariants verifies structural invariants that callers (such as
// File.IdentAt's binary search) rely on.
func checkInvariants(t testing.TB, src []byte, file *asm.File) {
	t.Helper()
	prevEnd := 0
	for i, id := range file.Idents {
		if id.Offset < 0 || id.OrigLen <= 0 || id.End() > len(src) {
			t.Fatalf("ident %d (%+v): invalid byte range [%d, %d) for len %d",
				i, id, id.Offset, id.End(), len(src))
		}
		if i > 0 && id.Offset < prevEnd {
			t.Fatalf("ident %d (%+v) overlaps or precedes previous end %d", i, id, prevEnd)
		}
		prevEnd = id.End()
		if got := file.IdentAt(id.Offset, id.End()); got == nil || *got != id {
			t.Fatalf("IdentAt(%d, %d) = %+v, want %+v", id.Offset, id.End(), got, id)
		}
	}
}

// TestGOROOTSmoke parses every .s file in GOROOT/src and checks parser invariants.
func TestGOROOTSmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping GOROOT walk in short mode")
	}
	srcDir := filepath.Join(testenv.GOROOT(t), "src")
	if _, err := os.Stat(srcDir); err != nil {
		t.Skipf("GOROOT/src not available: %v", err)
	}
	var count int
	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".s") {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		file := asm.Parse(protocol.URIFromPath(path), content)
		checkInvariants(t, content, file)
		count++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("expected to parse at least one .s file in GOROOT/src")
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte("TEXT ·f(SB), $0-0\n\tMOVQ (g_sched+gobuf_sp)(R10), AX\n\tRET\n"))
	f.Add([]byte("/* unterminated"))
	f.Add([]byte("#define M(x) \\\n\tCALL ·x(SB)\n"))
	f.Add([]byte("label: MOVQ $\"unterminated, AX; JMP label"))
	f.Add([]byte("DATA table<>+0(SB)/8, $·fn<ABIInternal>(SB)\n"))
	f.Add([]byte("DATA"))
	f.Fuzz(func(t *testing.T, data []byte) {
		file := asm.Parse(protocol.URIFromPath("fuzz.s"), data)
		checkInvariants(t, data, file)
	})
}
