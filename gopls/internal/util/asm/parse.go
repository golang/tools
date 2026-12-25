// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package asm provides a fault-tolerant parser for Go assembly files.
package asm

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/gopls/internal/protocol"
)

// Kind describes the nature of an identifier in an assembly file.
type Kind uint8

const (
	Invalid Kind = iota // reserved zero value; not used by Ident
	Ref                 // arbitrary reference to symbol or control label
	Text                // definition of TEXT (function) symbol
	Global              // definition of GLOBL (var) symbol
	Data                // initialization of GLOBL (var) symbol; effectively a reference
	Label               // definition of control label
)

func (k Kind) String() string {
	if int(k) < len(kindString) {
		return kindString[k]
	}
	return fmt.Sprintf("Kind(%d)", k)
}

var kindString = [...]string{
	Invalid: "invalid",
	Ref:     "ref",
	Text:    "text",
	Global:  "global",
	Data:    "data",
	Label:   "label",
}

// A File represents a parsed file of Go assembly language.
type File struct {
	// Idents holds the identifiers of the file, ordered by Offset;
	// [File.IdentAt] relies on that order for its binary search.
	Idents []Ident

	Mapper *protocol.Mapper
}

// IdentRange returns the protocol.Range for the identifier in this file.
func (f *File) IdentRange(ident Ident) (protocol.Range, error) {
	return f.Mapper.OffsetRange(ident.Offset, ident.Offset+ident.OrigLen)
}

// IdentLocation returns a protocol Location for the identifier in this file.
func (f *File) IdentLocation(ident Ident) (protocol.Location, error) {
	return f.Mapper.OffsetLocation(ident.Offset, ident.Offset+ident.OrigLen)
}

// IdentAt returns the identifier containing the byte range [start, end),
// or nil if none. Because [File.Idents] are ordered by Offset, the
// lookup uses a binary search.
func (f *File) IdentAt(start, end int) *Ident {
	// Find the last identifier whose Offset <= start.
	idx := sort.Search(len(f.Idents), func(i int) bool {
		return f.Idents[i].Offset > start
	})
	if idx == 0 {
		return nil
	}
	id := &f.Idents[idx-1]
	if end <= id.End() {
		return id
	}
	return nil
}

// IsLabel reports whether id denotes a control label: it is a label
// definition, or a bare reference to a label of the same name defined
// within the enclosing TEXT function.
func (f *File) IsLabel(id Ident) bool {
	if id.Kind == Label {
		return true
	}
	if id.Kind == Ref && id.Bare {
		lo, hi := f.FunctionRange(id.Offset)
		for _, label := range f.Idents {
			if label.Kind == Label &&
				label.Name == id.Name &&
				lo <= label.Offset && label.Offset < hi {
				return true
			}
		}
	}
	return false
}

// FunctionRange returns the byte range [start, end) of the TEXT function
// enclosing offset: start is the beginning of the line containing the
// enclosing TEXT directive, end is the beginning of the line containing
// the next TEXT directive, or len(content) if there is none. If offset
// precedes the first TEXT directive, the range covers from 0 to the
// first TEXT directive.
//
// TEXT directives are taken from the parsed file rather than re-detected
// here, so that scoping stays consistent with the identifiers the parser
// reports (e.g. a bare "TEXT" line with no symbol is not a boundary).
func (f *File) FunctionRange(offset int) (int, int) {
	content := f.Mapper.Content
	funcStart, funcEnd := 0, len(content)
	for i := range f.Idents {
		id := &f.Idents[i]
		if id.Kind != Text {
			continue
		}
		lineStart := id.Offset
		for lineStart > 0 && content[lineStart-1] != '\n' {
			lineStart--
		}
		if lineStart > offset {
			funcEnd = lineStart
			break
		}
		funcStart = lineStart
	}
	return funcStart, funcEnd
}

// Ident represents an identifier in an assembly file.
type Ident struct {
	Name    string // symbol name (after correcting [·∕]); Name[0]='.' => current package
	Offset  int    // zero-based byte offset
	OrigLen int    // original length of the symbol name (before cleanup)
	Kind    Kind
	Local   bool // whether the symbol uses the file-local <> suffix
	Bare    bool // whether a reference is an unadorned control-label candidate
}

// End returns the identifier's end offset.
func (id Ident) End() int { return id.Offset + id.OrigLen }

// Parse extracts identifiers from Go assembly files.
// Since it is a best-effort parser, it never returns an error.
func Parse(uri protocol.DocumentURI, content []byte) *File {
	p := parser{
		src: content,
		lex: newScanner(content),
	}
	for {
		s, ok := p.line()
		if !ok {
			break
		}
		p.parseStmt(s)
	}
	return &File{Idents: p.idents, Mapper: protocol.NewMapper(uri, content)}
}

// tokSpan is a [start, end) range of tokens in parser.tokBuf.
type tokSpan struct{ start, end int }

// stmt represents a single parsed assembly statement of the form:
//
//	{label:} WORD[.suffix] [ op {, op} ] (';' | '\n')
type stmt struct {
	labels   []token   // label definitions preceding this statement
	mnemonic token     // instruction or pseudo-op word (zero if label-only at EOF)
	operands []tokSpan // comma-separated operands (respecting () and [] nesting)
}

// parser mirrors the top-level line/statement structure of
// GOROOT/src/cmd/asm/internal/asm/parse.go, stripped of obj/arch
// dependencies and made fault-tolerant for IDE use.
type parser struct {
	src    []byte
	lex    scanner
	idents []Ident

	// Scratch buffers reused across statements to avoid per-operand allocations.
	labels   []token
	tokBuf   []token
	operands []tokSpan
}

// line consumes a single assembly statement from p.lex of the form
//
//	{label:} WORD[.suffix] [ arg {, arg} ] (';' | '\n' | EOF)
//
// Following cmd/asm/internal/asm/parse.go, labels are collected onto the
// statement they precede (or returned in a label-only stmt at EOF).
// The returned stmt aliases p's scratch buffers and is valid only until
// the next call to line.
func (p *parser) line() (stmt, bool) {
	p.labels = p.labels[:0]
	p.tokBuf = p.tokBuf[:0]
	p.operands = p.operands[:0]
next:
	// Skip empty lines and semicolons; handle '#' preprocessor directives.
	var tok token
	for {
		tok = p.lex.next()
		switch tok.kind {
		case '\n', ';':
			continue
		case tokDirective:
			// Emit pending labels before scanning the directive so File.Idents
			// stays strictly ordered by Offset.
			p.emitLabels(p.labels)
			p.labels = p.labels[:0]
			p.parseDirective()
			continue
		case tokEOF:
			if len(p.labels) > 0 {
				return stmt{labels: p.labels}, true
			}
			return stmt{}, false
		}
		break
	}

	// First token of a statement should be an identifier (label or mnemonic).
	// On unexpected syntax, skip to the end of the statement and keep going.
	if tok.kind != tokIdent {
		for tok.kind != '\n' && tok.kind != ';' && tok.kind != tokEOF {
			tok = p.lex.next()
		}
		goto next
	}

	word := tok
	suffixEnd := 0

	// Zero or more comma-separated operands, one per loop.
	for {
		opStart := len(p.tokBuf)
		nesting := 0
		for {
			tok = p.lex.next()
			if len(p.operands) == 0 && len(p.tokBuf) == opStart {
				// Instruction suffixes glued to the mnemonic (e.g. MOVW.P, VADD.I32).
				prevEnd := word.end()
				if suffixEnd > 0 {
					prevEnd = suffixEnd
				}
				if tok.kind == '.' && tok.offset == prevEnd {
					nextTok := p.lex.next()
					if nextTok.kind == tokIdent || nextTok.kind == tokNumber {
						suffixEnd = nextTok.end()
						continue
					}
					tok = nextTok
				} else if tok.kind == ':' && suffixEnd == 0 {
					p.labels = append(p.labels, word)
					goto next
				}
			}
			if tok.kind == tokEOF || tok.kind == '\n' || tok.kind == ';' {
				break
			}
			if nesting == 0 && tok.kind == ',' {
				break
			}
			switch tok.kind {
			case '(', '[':
				nesting++
			case ')', ']':
				if nesting > 0 {
					nesting--
				}
			}
			p.tokBuf = append(p.tokBuf, tok)
		}
		if len(p.tokBuf) > opStart {
			p.operands = append(p.operands, tokSpan{opStart, len(p.tokBuf)})
		}
		if tok.kind == tokEOF || tok.kind == '\n' || tok.kind == ';' {
			break
		}
	}

	return stmt{
		labels:   p.labels,
		mnemonic: word,
		operands: p.operands,
	}, true
}

func (p *parser) emitLabels(labels []token) {
	for _, lbl := range labels {
		p.idents = append(p.idents, Ident{
			Name:    lbl.text(p.src),
			Offset:  lbl.offset,
			OrigLen: lbl.length,
			Kind:    Label,
		})
	}
}

// parseDirective consumes a '#' preprocessor directive through '\n' or EOF.
// For #define, unambiguous '·'-qualified Go assembly symbols in the macro body
// (such as ·unspillArgs or ·rol16<>) are recorded as Ref identifiers, while
// macro names, formal parameters, and other directives (#include, #ifdef,
// #endif, ...) are skipped.
func (p *parser) parseDirective() {
	kw := p.lex.next()
	if kw.kind == '\n' || kw.kind == tokEOF {
		return
	}
	if kw.kind != tokIdent || string(kw.bytes(p.src)) != "define" {
		for tok := p.lex.next(); tok.kind != '\n' && tok.kind != tokEOF; tok = p.lex.next() {
		}
		return
	}

	// Skip macro name.
	name := p.lex.next()
	if name.kind == '\n' || name.kind == tokEOF {
		return
	}

	// Skip optional glued parameter list: #define NAME(a, b) ...
	tok := p.lex.next()
	if tok.kind == '(' && tok.offset == name.end() {
		for tok = p.lex.next(); tok.kind != ')' && tok.kind != '\n' && tok.kind != tokEOF; tok = p.lex.next() {
		}
		if tok.kind == '\n' || tok.kind == tokEOF {
			return
		}
		tok = p.lex.next()
	}

	p.tokBuf = p.tokBuf[:0]
	for tok.kind != '\n' && tok.kind != tokEOF {
		p.tokBuf = append(p.tokBuf, tok)
		tok = p.lex.next()
	}
	p.extractDotRefs(p.tokBuf)
	p.tokBuf = p.tokBuf[:0]
}

// extractDotRefs records unambiguous '·'-qualified Go assembly symbols from a
// #define macro body or function-like macro invocation argument list.
func (p *parser) extractDotRefs(toks []token) {
	for i := 0; i < len(toks); i++ {
		tok := toks[i]
		if tok.kind != tokIdent {
			continue
		}
		raw := tok.bytes(p.src)
		if !hasMiddleDot(raw) {
			continue
		}
		local, next := matchAngleSuffix(toks, i)
		p.idents = append(p.idents, Ident{
			Name:    cleanup(string(raw)),
			Kind:    Ref,
			Offset:  tok.offset,
			OrigLen: tok.length,
			Local:   local,
		})
		i = next
	}
}

func (p *parser) operandTokens(sp tokSpan) []token {
	return p.tokBuf[sp.start:sp.end]
}

// parseStmt records identifiers declared or referenced by s,
// following the pseudo-op dispatch in cmd/asm/internal/asm/parse.go.
func (p *parser) parseStmt(s stmt) {
	p.emitLabels(s.labels)
	if s.mnemonic.length == 0 {
		return
	}

	switch string(s.mnemonic.bytes(p.src)) {
	case "TEXT":
		if len(s.operands) > 0 {
			p.parseDeclSymbol(p.operandTokens(s.operands[0]), Text)
		}
		return
	case "GLOBL":
		if len(s.operands) > 0 {
			p.parseDeclSymbol(p.operandTokens(s.operands[0]), Global)
		}
		return
	case "DATA":
		if len(s.operands) > 0 {
			p.parseDeclSymbol(p.operandTokens(s.operands[0]), Data)
			// Remaining operands may contain symbol references (e.g. $·fn(SB)).
			for _, sp := range s.operands[1:] {
				p.parseOperandRefs(p.operandTokens(sp))
			}
		}
		return
	}

	// For function-like macro invocations whose '(' is glued to the macro
	// name (e.g. DISPATCH(runtime·call16, 16) or QR(V0, V4, V8, V12)),
	// bare arguments are opaque without macro expansion, but '·'-qualified
	// names are unambiguously Go assembly symbols.
	if len(s.operands) == 1 {
		op0 := p.operandTokens(s.operands[0])
		if len(op0) > 0 && op0[0].kind == '(' && op0[0].offset == s.mnemonic.end() {
			p.extractDotRefs(op0)
			return
		}
	}

	for _, sp := range s.operands {
		p.parseOperandRefs(p.operandTokens(sp))
	}
}

// parseDeclSymbol extracts the symbol declared in the first operand of a
// TEXT, GLOBL, or DATA directive, e.g.:
//
//	TEXT ·sym<ABIInternal>(SB), NOSPLIT, $12
//	DATA table<>+0(SB)/8, $1
func (p *parser) parseDeclSymbol(op []token, kind Kind) {
	if len(op) == 0 || op[0].kind != tokIdent {
		return
	}
	sym := op[0]
	local := len(op) >= 3 &&
		op[1].kind == '<' && op[2].kind == '>' &&
		op[1].offset == sym.end() && op[2].offset == op[1].end() &&
		(len(op) == 3 || op[3].kind != tokIdent)
	p.idents = append(p.idents, Ident{
		Name:    cleanup(sym.text(p.src)),
		Kind:    kind,
		Offset:  sym.offset,
		OrigLen: sym.length,
		Local:   local,
	})
}

// parseOperandRefs extracts likely symbol, control-label, and field-offset
// references from an instruction operand.
//
// TODO(adonovan): handle FP symbols correctly; sym+8(FP) is essentially a
// comment about stack slot 8, not a reference to a symbol with a declaration
// somewhere; so they form an equivalence class without a canonical declaration.
//
// TODO(adonovan): handle pseudoregisters and field references such as:
//
//	MOVD	$runtime·g0(SB), g      // pseudoreg
//	MOVD	R0, g_stackguard0(g)    // field ref
func (p *parser) parseOperandRefs(op []token) {
	bare := len(op) == 1 && op[0].kind == tokIdent
	p.scanOperandTokens(op, bare)
}

func (p *parser) scanOperandTokens(op []token, bare bool) {
	for i := 0; i < len(op); i++ {
		tok := op[i]
		switch tok.kind {
		case tokIdent:
			raw := tok.bytes(p.src)
			local, next := matchAngleSuffix(op, i)
			if local || isSymbolIdent(raw) {
				p.idents = append(p.idents, Ident{
					Name:    cleanup(string(raw)),
					Kind:    Ref,
					Offset:  tok.offset,
					OrigLen: tok.length,
					Local:   local,
					Bare:    bare,
				})
			}
			i = next

		case '(':
			closeIdx := matchingClose(op, i, '(', ')')
			if closeIdx < 0 {
				continue
			}
			inner := op[i+1 : closeIdx]
			// Scan parenthesized offset expressions such as "(g_stack+stack_lo)(g)"
			// or "$(const_a+const_b)", while skipping base/index register groups
			// like "(g)", "(SB)", "(R10)", and "(BX*4)".
			if !isSingleRegG(inner, p.src) &&
				(closeIdx+1 < len(op) && op[closeIdx+1].kind == '(' ||
					i > 0 && op[i-1].kind == '$' ||
					hasArithOp(inner)) {
				p.scanOperandTokens(inner, false)
			}
			i = closeIdx

		case '[':
			// Skip ARM register lists such as [R0-R4,R6].
			if closeIdx := matchingClose(op, i, '[', ']'); closeIdx >= 0 {
				i = closeIdx
			}
		}
	}
}

// matchAngleSuffix checks whether op[i] is immediately followed by a file-local
// "<>" suffix or an "<ABI>" selector, returning whether the symbol is file-local
// and the index of the last consumed token.
func matchAngleSuffix(op []token, i int) (local bool, next int) {
	tok := op[i]
	if i+1 >= len(op) || op[i+1].kind != '<' || op[i+1].offset != tok.end() {
		return false, i
	}
	if i+2 < len(op) && op[i+2].kind == '>' && op[i+2].offset == op[i+1].end() {
		// "table<>(SB)" / "table<>+0(SB)" is file-local;
		// malformed "foo<>bar(SB)" is not.
		if i+3 == len(op) || op[i+3].kind != tokIdent {
			return true, i + 2
		}
		return false, i + 3
	}
	// Skip ABI selector such as "<ABIInternal>".
	j := i + 1
	for j < len(op) && op[j].kind != '>' && op[j].kind != '(' {
		j++
	}
	if j < len(op) && op[j].kind == '>' {
		return false, j
	}
	return false, j - 1
}

func matchingClose(op []token, openIdx int, open, close scanToken) int {
	depth := 0
	for i := openIdx; i < len(op); i++ {
		switch op[i].kind {
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func isSingleRegG(toks []token, src []byte) bool {
	return len(toks) == 1 && toks[0].kind == tokIdent && string(toks[0].bytes(src)) == "g"
}

func hasArithOp(toks []token) bool {
	for _, t := range toks {
		switch t.kind {
		case '+', '-', '*', '/', '|', '&', '^', tokLSH, tokRSH:
			return true
		}
	}
	return false
}

var middleDotBytes = []byte("·")

func hasMiddleDot(b []byte) bool {
	return len(b) > len(middleDotBytes) && bytes.Contains(b, middleDotBytes)
}

// isSymbolIdent reports whether an operand identifier token is likely a
// symbol, label, or field-offset name rather than a register or all-caps
// macro/flag constant.
func isSymbolIdent(b []byte) bool {
	if hasMiddleDot(b) {
		return true
	}
	for len(b) > 0 {
		if b[0] < utf8.RuneSelf {
			if 'a' <= b[0] && b[0] <= 'z' {
				return true
			}
			b = b[1:]
			continue
		}
		r, size := utf8.DecodeRune(b)
		if unicode.IsLower(r) {
			return true
		}
		b = b[size:]
	}
	return false
}

// cleanup converts a symbol name from assembler syntax to linker syntax.
func cleanup(sym string) string {
	return repl.Replace(sym)
}

var repl = strings.NewReplacer(
	"·", ".", // (U+00B7 MIDDLE DOT)
	"∕", "/", // (U+2215 DIVISION SLASH)
)
