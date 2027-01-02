// Copyright 2024 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The semtok package provides an encoder for LSP's semantic tokens.
package semtok

import (
	"cmp"
	"slices"
)

// A Token provides the extent and semantics of a token.
type Token struct {
	Line, Start uint32 // 0-based UTF-16 index
	Len         uint32 // in UTF-16 codes
	Type        Type
	Modifiers   []Modifier
}

type Type string

const (
	// These are the tokens defined by LSP 3.18, but a client is
	// free to send its own set; any tokens that the server emits
	// that are not in this set are simply not encoded in the bitfield.
	TokComment   Type = "comment"       // for a comment
	TokFunction  Type = "function"      // for a function
	TokKeyword   Type = "keyword"       // for a keyword
	TokLabel     Type = "label"         // for a control label (LSP 3.18)
	TokMacro     Type = "macro"         // for text/template tokens
	TokMethod    Type = "method"        // for a method
	TokNamespace Type = "namespace"     // for an imported package name
	TokNumber    Type = "number"        // for a numeric literal
	TokOperator  Type = "operator"      // for an operator
	TokParameter Type = "parameter"     // for a parameter variable
	TokProperty  Type = "property"      // for a struct field
	TokString    Type = "string"        // for a string literal
	TokType      Type = "type"          // for a type name (plus other uses)
	TokTypeParam Type = "typeParameter" // for a type parameter
	TokVariable  Type = "variable"      // for a var or const
	// The section below defines a subset of token types in standard token types
	// that gopls does not use.
	//
	// If you move types to above, document it in
	// gopls/doc/features/passive.md#semantic-tokens.
	//
	// Sync any changes below with the vscode-go custom token type list.
	// See: extension/src/language/goSemanticTokens.ts
	// TokClass      Type = "class"
	// TokDecorator  Type = "decorator"
	// TokEnum       Type = "enum"
	// TokEnumMember Type = "enumMember"
	// TokEvent      Type = "event"
	// TokInterface  Type = "interface"
	// TokModifier   Type = "modifier"
	// TokRegexp     Type = "regexp"
	// TokStruct     Type = "struct"
)

// Types is a slice of types gopls will return as its server capabilities.
var Types = []Type{
	TokNamespace,
	TokType,
	TokTypeParam,
	TokParameter,
	TokProperty,
	TokVariable,
	TokFunction,
	TokMethod,
	TokMacro,
	TokKeyword,
	TokComment,
	TokString,
	TokNumber,
	TokOperator,
	TokLabel,
}

type Modifier string

const (
	// LSP 3.18 standard modifiers
	// As with Types, clients get only the modifiers they request.
	//
	// The section below defines a subset of modifiers in standard modifiers
	// that gopls understand.
	ModDefaultLibrary Modifier = "defaultLibrary" // for predeclared symbols
	ModDefinition     Modifier = "definition"     // for the declaring identifier of a symbol
	ModReadonly       Modifier = "readonly"       // for constants (TokVariable)
	ModStatic         Modifier = "static"         // for package-level variables and constants
	// The section below defines the rest of the modifiers in standard modifiers
	// that gopls does not use.
	//
	// If you move modifiers to above, document it in
	// gopls/doc/features/passive.md#semantic-tokens.
	// ModAbstract      Modifier = "abstract"
	// ModAsync         Modifier = "async"
	// ModDeclaration   Modifier = "declaration"
	// ModDeprecated    Modifier = "deprecated"
	// ModDocumentation Modifier = "documentation"
	// ModModification  Modifier = "modification"

	// non-standard modifiers
	//
	// Since the type of a symbol is orthogonal to its kind,
	// (e.g. a variable can have function type),
	// we use modifiers for the top-level type constructor.
	//
	// Sync any changes below with the vscode-go custom token modifier list.
	// See: extension/src/language/goSemanticTokens.ts
	ModArray     Modifier = "array"
	ModBool      Modifier = "bool"
	ModChan      Modifier = "chan"
	ModFormat    Modifier = "format" // for format string directives such as "%s"
	ModInterface Modifier = "interface"
	ModMap       Modifier = "map"
	ModNumber    Modifier = "number"
	ModPointer   Modifier = "pointer"
	ModSignature Modifier = "signature" // for function types
	ModSlice     Modifier = "slice"
	ModString    Modifier = "string"
	ModStruct    Modifier = "struct"
	ModShadowing Modifier = "shadowing" // for the declaration and each use of a shadowing symbol
	ModReceiver  Modifier = "receiver"  // for method receivers (TokParameter)
)

// Modifiers is a slice of modifiers gopls will return as its server capabilities.
var Modifiers = []Modifier{
	// LSP 3.18 standard modifiers.
	ModDefinition,
	ModReadonly,
	ModDefaultLibrary,
	ModStatic,
	// Additional custom modifiers.
	ModArray,
	ModBool,
	ModChan,
	ModFormat,
	ModInterface,
	ModMap,
	ModNumber,
	ModPointer,
	ModSignature,
	ModSlice,
	ModString,
	ModStruct,
	ModShadowing,
	ModReceiver,
}

// Encode returns the LSP encoding of a sequence of tokens.
// encodeType and encodeModifier maps control which types and modifiers are
// included in the response. A type or modifier must exist in the map and map
// to true to be included in the output.
func Encode(
	tokens []Token,
	encodeType map[Type]bool,
	encodeModifier map[Modifier]bool) []uint32 {

	// Binary operators, at least, will be out of order.
	slices.SortFunc(tokens, func(x, y Token) int {
		if d := cmp.Compare(x.Line, y.Line); d != 0 {
			return d
		}
		return cmp.Compare(x.Start, y.Start)
	})

	typeMap := make(map[Type]uint32)
	for i, t := range Types {
		if enable, ok := encodeType[t]; ok && enable {
			typeMap[Type(t)] = uint32(i)
		}
	}

	modMap := make(map[Modifier]uint32)
	for i, m := range Modifiers {
		if enable, ok := encodeModifier[m]; ok && enable {
			modMap[Modifier(m)] = 1 << i
		}
	}

	// Each semantic token needs five values but some tokens might be skipped.
	// See "Integer Encoding for Tokens":
	// https://microsoft.github.io/language-server-protocol/specifications/lsp/3.17/specification/#textDocument_semanticTokens
	code := make([]uint32, 0, 5*len(tokens))
	var prev Token // Line=Start=0
	for _, token := range tokens {
		tokenType, ok := typeMap[token.Type]
		if !ok {
			continue // client explicitly disabled this type
		}
		var (
			deltaLine      = token.Line - prev.Line
			deltaStart     = token.Start - prev.Start // same line: delta encoding of start
			tokenModifiers uint32
		)
		if deltaLine > 0 {
			deltaStart = token.Start // new line: absolute encoding of start
		}
		for _, s := range token.Modifiers {
			tokenModifiers |= modMap[s] // zero if client explicitly disabled this modifier
		}
		code = append(code, deltaLine, deltaStart, token.Len, tokenType, tokenModifiers)
		prev = token
	}
	return code
}
