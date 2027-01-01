// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package asm

import (
	"unicode"
	"unicode/utf8"
)

// scanToken represents a lexical token kind, following cmd/asm/internal/lex:
// single-byte ASCII punctuation (such as ':', ';', ',', '(', ')', '[', ']',
// '<', '>', '$', '+', '\n') is represented by its rune value; multi-character
// and compound tokens use negative values.
type scanToken rune

const (
	tokEOF scanToken = -(iota + 1)
	tokIdent
	tokNumber
	tokString
	tokDirective // '#' at the start of a logical line
	// Two-character shift/rotate operators matching cmd/asm/internal/lex.
	tokLSH // <<
	tokRSH // >>
	tokARR // ->
	tokROT // @>
)

// token is a lexical token with its exact byte range in the source file.
type token struct {
	kind   scanToken
	offset int // zero-based byte offset in source
	length int // raw byte length in source
}

func (t token) end() int                { return t.offset + t.length }
func (t token) bytes(src []byte) []byte { return src[t.offset:t.end()] }
func (t token) text(src []byte) string  { return string(t.bytes(src)) }

// scanner is a fault-tolerant byte scanner for Go assembly.
// It handles // and /* */ comments, quoted literals, backslash line
// continuations, and # preprocessor directives without ever failing;
// scanning tokens performs no heap allocations.
type scanner struct {
	src         []byte
	pos         int
	atLineStart bool // true before the first non-space token of a logical line
}

func newScanner(src []byte) scanner {
	return scanner{src: src, atLineStart: true}
}

// next returns the next token from the input, or tokEOF at end of file.
func (s *scanner) next() token {
	s.skipTrivia()
	if s.pos >= len(s.src) {
		return token{kind: tokEOF, offset: len(s.src)}
	}

	off := s.pos
	c := s.src[off]

	if c == '\n' {
		s.pos++
		s.atLineStart = true
		return token{kind: '\n', offset: off, length: 1}
	}

	wasLineStart := s.atLineStart
	s.atLineStart = false

	if c == '#' && wasLineStart {
		s.pos++
		return token{kind: tokDirective, offset: off, length: 1}
	}

	switch c {
	case '"', '\'', '`':
		return s.scanString(c)
	case '<':
		if s.pos+1 < len(s.src) && s.src[s.pos+1] == '<' {
			s.pos += 2
			return token{kind: tokLSH, offset: off, length: 2}
		}
	case '>':
		if s.pos+1 < len(s.src) && s.src[s.pos+1] == '>' {
			s.pos += 2
			return token{kind: tokRSH, offset: off, length: 2}
		}
	case '-':
		if s.pos+1 < len(s.src) && s.src[s.pos+1] == '>' {
			s.pos += 2
			return token{kind: tokARR, offset: off, length: 2}
		}
	case '@':
		if s.pos+1 < len(s.src) && s.src[s.pos+1] == '>' {
			s.pos += 2
			return token{kind: tokROT, offset: off, length: 2}
		}
	}

	if '0' <= c && c <= '9' {
		return s.scanNumber()
	}

	if isASCIIIdentStart(c) {
		return s.scanIdent()
	}
	if c >= utf8.RuneSelf {
		r, size := utf8.DecodeRune(s.src[off:])
		if isIdentRune(r, 0) {
			return s.scanIdent()
		}
		s.pos += size
		return token{kind: scanToken(r), offset: off, length: size}
	}

	s.pos++
	return token{kind: scanToken(c), offset: off, length: 1}
}

// skipTrivia advances past horizontal whitespace, comments, and backslash
// line continuations.
func (s *scanner) skipTrivia() {
	for s.pos < len(s.src) {
		switch s.src[s.pos] {
		case ' ', '\t', '\r', '\v', '\f':
			s.pos++
		case '/':
			if s.pos+1 < len(s.src) && s.src[s.pos+1] == '/' {
				s.skipLineComment()
				continue
			}
			if s.pos+1 < len(s.src) && s.src[s.pos+1] == '*' {
				s.skipBlockComment()
				continue
			}
			return
		case '\\':
			if s.skipLineContinuation() {
				continue
			}
			return
		default:
			return
		}
	}
}

// skipLineComment skips from // up to (but not including) '\n' or EOF.
func (s *scanner) skipLineComment() {
	s.pos += 2
	for s.pos < len(s.src) && s.src[s.pos] != '\n' {
		s.pos++
	}
}

// skipBlockComment skips from /* through */ (or to EOF if unterminated).
func (s *scanner) skipBlockComment() {
	s.pos += 2
	for s.pos < len(s.src) {
		if s.src[s.pos] == '\n' {
			s.atLineStart = true
		}
		if s.src[s.pos] == '*' && s.pos+1 < len(s.src) && s.src[s.pos+1] == '/' {
			s.pos += 2
			return
		}
		s.pos++
	}
}

// skipLineContinuation skips a backslash followed by \n or \r\n.
func (s *scanner) skipLineContinuation() bool {
	if s.pos+1 < len(s.src) && s.src[s.pos+1] == '\n' {
		s.pos += 2
		return true
	}
	if s.pos+2 < len(s.src) && s.src[s.pos+1] == '\r' && s.src[s.pos+2] == '\n' {
		s.pos += 3
		return true
	}
	return false
}

// scanString scans a "...", '...', or `...` literal. Unterminated "..." and
// '...' literals stop before '\n' so a missing quote cannot swallow the rest
// of the file.
func (s *scanner) scanString(quote byte) token {
	off := s.pos
	s.pos++ // skip opening quote
	for s.pos < len(s.src) {
		c := s.src[s.pos]
		if c == quote {
			s.pos++
			break
		}
		if quote != '`' {
			if c == '\n' {
				break
			}
			if c == '\\' && s.pos+1 < len(s.src) && s.src[s.pos+1] != '\n' {
				s.pos += 2
				continue
			}
		}
		s.pos++
	}
	return token{kind: tokString, offset: off, length: s.pos - off}
}

// scanNumber scans an integer or floating-point numeric literal (including
// 0x/0b/0o prefixes, underscores, and scientific/hex exponents).
func (s *scanner) scanNumber() token {
	off := s.pos
	if s.src[s.pos] == '0' && s.pos+1 < len(s.src) {
		switch s.src[s.pos+1] {
		case 'x', 'X':
			s.pos += 2
			s.scanDigits(isHexDigit)
			if s.pos < len(s.src) && s.src[s.pos] == '.' {
				s.pos++
				s.scanDigits(isHexDigit)
			}
			if s.pos < len(s.src) && (s.src[s.pos] == 'p' || s.src[s.pos] == 'P') {
				s.scanExponent()
			}
			return token{kind: tokNumber, offset: off, length: s.pos - off}
		case 'b', 'B', 'o', 'O':
			s.pos += 2
			s.scanDigits(isDecimalDigit)
			return token{kind: tokNumber, offset: off, length: s.pos - off}
		}
	}
	s.scanDigits(isDecimalDigit)
	if s.pos+1 < len(s.src) && s.src[s.pos] == '.' && isDecimalDigit(s.src[s.pos+1]) {
		s.pos++
		s.scanDigits(isDecimalDigit)
	}
	if s.pos < len(s.src) && (s.src[s.pos] == 'e' || s.src[s.pos] == 'E') {
		s.scanExponent()
	}
	return token{kind: tokNumber, offset: off, length: s.pos - off}
}

func (s *scanner) scanDigits(valid func(byte) bool) {
	for s.pos < len(s.src) && (valid(s.src[s.pos]) || s.src[s.pos] == '_') {
		s.pos++
	}
}

func (s *scanner) scanExponent() {
	s.pos++ // skip e/E/p/P
	if s.pos < len(s.src) && (s.src[s.pos] == '+' || s.src[s.pos] == '-') {
		s.pos++
	}
	s.scanDigits(isDecimalDigit)
}

func (s *scanner) scanIdent() token {
	off := s.pos
	i := 0
	for s.pos < len(s.src) {
		c := s.src[s.pos]
		if c < utf8.RuneSelf {
			if isASCIIIdentStart(c) || (i > 0 && isDecimalDigit(c)) {
				s.pos++
				i++
				continue
			}
			break
		}
		r, size := utf8.DecodeRune(s.src[s.pos:])
		if !isIdentRune(r, i) {
			break
		}
		s.pos += size
		i++
	}
	return token{kind: tokIdent, offset: off, length: s.pos - off}
}

func isASCIIIdentStart(c byte) bool {
	return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || c == '_'
}

func isDecimalDigit(c byte) bool {
	return '0' <= c && c <= '9'
}

func isHexDigit(c byte) bool {
	return isDecimalDigit(c) || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F')
}

// -- plundered from GOROOT/src/cmd/asm/internal/lex/tokenizer.go --

// We want center dot (·) and division slash (∕) to work as identifier characters.
func isIdentRune(ch rune, i int) bool {
	if unicode.IsLetter(ch) {
		return true
	}
	switch ch {
	case '_': // Underscore; traditional.
		return true
	case '\u00B7': // Represents the period in runtime.exit. U+00B7 '·' middle dot
		return true
	case '\u2215': // Represents the slash in runtime/debug.setGCPercent. U+2215 '∕' division slash
		return true
	}
	// Digits are OK only after the first character.
	return i > 0 && unicode.IsDigit(ch)
}
