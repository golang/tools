// Copyright 2010 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package structtag

import (
	_ "embed"
	"errors"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"fmt"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/internal/analysis/analyzerutil"
	"golang.org/x/tools/internal/astutil"
	"golang.org/x/tools/internal/cursorutil"
)

//go:embed doc.go
var doc string

var Analyzer = &analysis.Analyzer{
	Name:             "structtag",
	Doc:              analyzerutil.MustExtractDoc(doc, "structtag"),
	URL:              "https://pkg.go.dev/golang.org/x/tools/go/analysis/passes/structtag",
	Requires:         []*analysis.Analyzer{inspect.Analyzer},
	RunDespiteErrors: true,
	Run:              run,
}

func run(pass *analysis.Pass) (any, error) {
	inspect := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)

	for n := range cursorutil.PreorderFor[*ast.StructType](inspect.Root()) {
		styp, ok := pass.TypesInfo.Types[n].Type.(*types.Struct)
		// Type information may be incomplete.
		if !ok {
			continue
		}
		var seen namesSeen
		for i := 0; i < styp.NumFields(); i++ {
			field := styp.Field(i)
			tag := styp.Tag(i)
			checkCanonicalFieldTag(pass, n, field, tag, &seen)
		}
	}
	return nil, nil
}

// namesSeen keeps track of encoding tags by their key, name, and nested level
// from the initial struct. The level is taken into account because equal
// encoding key names only conflict when at the same level; otherwise, the lower
// level shadows the higher level.
type namesSeen map[uniqueName]token.Pos

type uniqueName struct {
	key   string // "xml" or "json"
	name  string // the encoding name
	level int    // anonymous struct nesting level
}

func (s *namesSeen) Get(key, name string, level int) (token.Pos, bool) {
	if *s == nil {
		*s = make(map[uniqueName]token.Pos)
	}
	pos, ok := (*s)[uniqueName{key, name, level}]
	return pos, ok
}

func (s *namesSeen) Set(key, name string, level int, pos token.Pos) {
	if *s == nil {
		*s = make(map[uniqueName]token.Pos)
	}
	(*s)[uniqueName{key, name, level}] = pos
}

var checkTagDups = []string{"json", "xml"}
var checkTagSpaces = map[string]bool{"json": true, "xml": true, "asn1": true}

// checkCanonicalFieldTag checks a single struct field tag.
// The field belongs to the struct type whose syntax is given.
func checkCanonicalFieldTag(pass *analysis.Pass, syntax *ast.StructType, field *types.Var, tag string, seen *namesSeen) {
	if strings.HasPrefix(pass.Pkg.Path(), "encoding/") {
		// These packages know how to use their own APIs.
		// Sometimes they are testing what happens to incorrect programs.
		return
	}

	for _, key := range checkTagDups {
		checkTagDuplicates(pass, tag, key, field, field, seen, 1)
	}

	if err := validateStructTag(tag); err != nil {
		pass.Report(analysis.Diagnostic{
			Pos:     field.Pos(),
			End:     field.Pos() + token.Pos(len(field.Name())),
			Message: fmt.Sprintf("struct field tag %#q not compatible with reflect.StructTag.Get: %s", tag, err),
		})
	}

	for _, key := range [...]string{"json", "xml"} {
		checkTagName(pass, syntax, field, tag, key)
	}

	// Check for use of json or xml tags with unexported fields.

	// Embedded struct. Nothing to do for now, but that
	// may change, depending on what happens with issue 7363.
	// TODO(adonovan): investigate, now that issue is fixed.
	if field.Anonymous() {
		return
	}

	if field.Exported() {
		return
	}

	for _, enc := range [...]string{"json", "xml"} {
		switch reflect.StructTag(tag).Get(enc) {
		// Ignore warning if the field not exported and the tag is marked as
		// ignored.
		case "", "-":
		default:
			pass.Report(analysis.Diagnostic{
				Pos:     field.Pos(),
				End:     field.Pos() + token.Pos(len(field.Name())),
				Message: fmt.Sprintf("struct field %s has %s tag but is not exported", field.Name(), enc),
			})
			return
		}
	}
}

// checkTagName reports a json or xml tag whose name component is
// almost certainly a mistake, because it sets the name of the field
// when its author meant to do something else:
//
//   - A tag such as `json:"-,omitempty"` does not omit the field.
//     Only the tag "-" by itself does that; "-" followed by options
//     names the field "-", so the field is encoded and, more
//     dangerously, can be set by decoding an object with that key.
//     In XML the result is an element or attribute named "-",
//     which is not well-formed.
//
//   - The tag `json:"omitempty"` does not set the omitempty option.
//     Options must follow a comma, as in `json:",omitempty"`;
//     without one, the field is named "omitempty".
//
// A tag whose name is followed by a comma and nothing else, as in
// `json:"-,"`, is not reported. The comma serves no purpose but to say
// that what precedes it is the name, and encoding/json documents that
// form as the way to name a field "-". Nor is the name "omitempty"
// reported if the tag also sets that option, or if it is the name
// of the Go field as well, since then it is evidently meant as a name.
//
// Each diagnostic offers to change the tag to what was probably meant.
//
// See go.dev/issue/74376.
func checkTagName(pass *analysis.Pass, syntax *ast.StructType, field *types.Var, tag, key string) {
	val, ok := reflect.StructTag(tag).Lookup(key)
	if !ok || !tagNamesField(key, field) {
		return
	}
	name, opts, found := strings.Cut(val, ",")
	var (
		meant string // what the author meant the tag to do
		fixed string // the tag value that does it
	)
	switch {
	case name == "-" && opts != "":
		meant, fixed = "omitting it", "-"
	case name == "omitempty" && (!found || opts != "") &&
		!slices.Contains(strings.Split(opts, ","), name) &&
		!strings.EqualFold(strings.ReplaceAll(field.Name(), "_", ""), name):
		meant, fixed = "setting the option", ","+val
	default:
		return
	}
	lit := tagLiteral(syntax, field)
	if lit == nil {
		return // can't happen: the field has a tag
	}
	diag := analysis.Diagnostic{
		Pos:     lit.Pos(),
		End:     lit.End(),
		Message: fmt.Sprintf("struct field %s has %s tag %#q, which names the field %q rather than %s", field.Name(), key, val, name, meant),
	}
	// Offer a fix, unless the value is written with escapes,
	// which would make the edit hard to get right.
	if start, end, ok := tagValueOffsets(tag, key); ok && tag[start:end] == val {
		rng := astutil.RangeInStringLiteral(lit, start, end)
		diag.SuggestedFixes = []analysis.SuggestedFix{{
			Message: fmt.Sprintf("Change %s tag to %#q", key, fixed),
			TextEdits: []analysis.TextEdit{{
				Pos:     rng.Pos(),
				End:     rng.End(),
				NewText: []byte(fixed),
			}},
		}}
	}
	pass.Report(diag)
}

// tagNamesField reports whether the encoding package for the given
// key, "json" or "xml", would use the name in a tag of the field.
func tagNamesField(key string, field *types.Var) bool {
	switch key {
	case "json":
		// encoding/json ignores unexported fields, other than
		// embedded fields of struct type.
		return field.Exported() || embedsStruct(field)
	case "xml":
		// encoding/xml ignores unexported fields too. It also
		// ignores the name in the tag of an embedded field of
		// struct type, whose fields it promotes whatever the tag
		// says, unless it is "-". The tag of the XMLName field
		// names the element for the struct itself, so its name
		// is surely meant as one.
		return field.Exported() && !embedsStruct(field) && field.Name() != "XMLName"
	}
	return false
}

// embedsStruct reports whether field is an embedded field
// whose type is a struct or a pointer to one.
func embedsStruct(field *types.Var) bool {
	if !field.Anonymous() {
		return false
	}
	typ := field.Type()
	if ptr, ok := typ.Underlying().(*types.Pointer); ok {
		typ = ptr.Elem()
	}
	_, ok := typ.Underlying().(*types.Struct)
	return ok
}

// tagLiteral returns the tag of the given field of the struct type,
// as it is written in the source.
func tagLiteral(syntax *ast.StructType, field *types.Var) *ast.BasicLit {
	for _, f := range syntax.Fields.List {
		if astutil.NodeContainsPos(f, field.Pos()) {
			return f.Tag
		}
	}
	return nil
}

// tagValueOffsets returns the offsets within tag of the value of the
// first key:"value" pair with the given key. The value is the text
// between the quotes, which is the value that reflect.StructTag.Lookup
// returns only if that text contains no escape sequences.
func tagValueOffsets(tag, key string) (start, end int, ok bool) {
	// This code is based on the StructTag.Lookup code in package reflect.
	for i := 0; i < len(tag); {
		// Skip leading space.
		for i < len(tag) && tag[i] == ' ' {
			i++
		}
		// Scan to colon.
		j := i
		for j < len(tag) && tag[j] > ' ' && tag[j] != ':' && tag[j] != '"' && tag[j] != 0x7f {
			j++
		}
		if j == i || j+1 >= len(tag) || tag[j] != ':' || tag[j+1] != '"' {
			break
		}
		name := tag[i:j]

		// Scan quoted string to find value.
		i = j + 2
		j = i
		for j < len(tag) && tag[j] != '"' {
			if tag[j] == '\\' {
				j++
			}
			j++
		}
		if j >= len(tag) {
			break
		}
		if name == key {
			return i, j, true
		}
		i = j + 1
	}
	return 0, 0, false
}

// checkTagDuplicates checks a single struct field tag to see if any tags are
// duplicated. nearest is the field that's closest to the field being checked,
// while still being part of the top-level struct type.
func checkTagDuplicates(pass *analysis.Pass, tag, key string, nearest, field *types.Var, seen *namesSeen, level int) {
	val := reflect.StructTag(tag).Get(key)
	if val == "-" {
		// Ignored, even if the field is anonymous.
		return
	}
	if val == "" || val[0] == ',' {
		if !field.Anonymous() {
			// Ignored if the field isn't anonymous.
			return
		}
		typ, ok := field.Type().Underlying().(*types.Struct)
		if !ok {
			return
		}
		for i := 0; i < typ.NumFields(); i++ {
			field := typ.Field(i)
			if !field.Exported() {
				continue
			}
			tag := typ.Tag(i)
			checkTagDuplicates(pass, tag, key, nearest, field, seen, level+1)
		}
		return
	}
	if key == "xml" && field.Name() == "XMLName" {
		// XMLName defines the XML element name of the struct being
		// checked. That name cannot collide with element or attribute
		// names defined on other fields of the struct. Vet does not have a
		// check for untagged fields of type struct defining their own name
		// by containing a field named XMLName; see issue 18256.
		return
	}
	if i := strings.Index(val, ","); i >= 0 {
		if key == "xml" {
			// Use a separate namespace for XML attributes.
			if slices.Contains(strings.Split(val[i:], ","), "attr") {
				key += " attribute" // Key is part of the error message.
			}
		}
		val = val[:i]
	}
	if pos, ok := seen.Get(key, val, level); ok {
		alsoPos := pass.Fset.Position(pos)
		alsoPos.Column = 0

		// Make the "also at" position relative to the current position,
		// to ensure that all warnings are unambiguous and correct. For
		// example, via anonymous struct fields, it's possible for the
		// two fields to be in different packages and directories.
		thisPos := pass.Fset.Position(field.Pos())
		rel, err := filepath.Rel(filepath.Dir(thisPos.Filename), alsoPos.Filename)
		if err != nil {
			// Possibly because the paths are relative; leave the
			// filename alone.
		} else {
			alsoPos.Filename = rel
		}

		pass.Report(analysis.Diagnostic{
			Pos:     nearest.Pos(),
			End:     nearest.Pos() + token.Pos(len(nearest.Name())),
			Message: fmt.Sprintf("struct field %s repeats %s tag %q also at %s", field.Name(), key, val, alsoPos),
		})
	} else {
		seen.Set(key, val, level, field.Pos())
	}
}

var (
	errTagSyntax      = errors.New("bad syntax for struct tag pair")
	errTagKeySyntax   = errors.New("bad syntax for struct tag key")
	errTagValueSyntax = errors.New("bad syntax for struct tag value")
	errTagValueSpace  = errors.New("suspicious space in struct tag value")
	errTagSpace       = errors.New("key:\"value\" pairs not separated by spaces")
)

// validateStructTag parses the struct tag and returns an error if it is not
// in the canonical format, which is a space-separated list of key:"value"
// settings. The value may contain spaces.
func validateStructTag(tag string) error {
	// This code is based on the StructTag.Lookup code in package reflect.

	n := 0
	for ; tag != ""; n++ {
		if n > 0 && tag != "" && tag[0] != ' ' {
			// More restrictive than reflect, but catches likely mistakes
			// like `x:"foo",y:"bar"`, which parses as `x:"foo" ,y:"bar"` with second key ",y".
			return errTagSpace
		}
		// Skip leading space.
		i := 0
		for i < len(tag) && tag[i] == ' ' {
			i++
		}
		tag = tag[i:]
		if tag == "" {
			break
		}

		// Scan to colon. A space, a quote or a control character is a syntax error.
		// Strictly speaking, control chars include the range [0x7f, 0x9f], not just
		// [0x00, 0x1f], but in practice, we ignore the multi-byte control characters
		// as it is simpler to inspect the tag's bytes than the tag's runes.
		i = 0
		for i < len(tag) && tag[i] > ' ' && tag[i] != ':' && tag[i] != '"' && tag[i] != 0x7f {
			i++
		}
		if i == 0 {
			return errTagKeySyntax
		}
		if i+1 >= len(tag) || tag[i] != ':' {
			return errTagSyntax
		}
		if tag[i+1] != '"' {
			return errTagValueSyntax
		}
		key := tag[:i]
		tag = tag[i+1:]

		// Scan quoted string to find value.
		i = 1
		for i < len(tag) && tag[i] != '"' {
			if tag[i] == '\\' {
				i++
			}
			i++
		}
		if i >= len(tag) {
			return errTagValueSyntax
		}
		qvalue := tag[:i+1]
		tag = tag[i+1:]

		value, err := strconv.Unquote(qvalue)
		if err != nil {
			return errTagValueSyntax
		}

		if !checkTagSpaces[key] {
			continue
		}

		switch key {
		case "xml":
			// If the first or last character in the XML tag is a space, it is
			// suspicious.
			if strings.Trim(value, " ") != value {
				return errTagValueSpace
			}

			// If there are multiple spaces, they are suspicious.
			if strings.Count(value, " ") > 1 {
				return errTagValueSpace
			}

			// If there is no comma, skip the rest of the checks.
			comma := strings.IndexRune(value, ',')
			if comma < 0 {
				continue
			}

			// If the character before a comma is a space, this is suspicious.
			if comma > 0 && value[comma-1] == ' ' {
				return errTagValueSpace
			}
			value = value[comma+1:]
		case "json":
			// JSON allows using spaces in the name, so skip it.
			comma := strings.IndexRune(value, ',')
			if comma < 0 {
				continue
			}
			value = value[comma+1:]
		}

		if strings.IndexByte(value, ' ') >= 0 {
			return errTagValueSpace
		}
	}
	return nil
}
