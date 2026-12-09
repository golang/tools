// Package a refers to [T] and [T.Missing0]. // want `doc link .T.Missing0. refers to unknown field or method T.Missing0`
package a

import (
	"b"
	"syscall"
)

var (
	_ = b.Func
	_ syscall.Errno
)

// Resolved links are not reported:
// [T], [*T], [T.Field], [T.Method], [Embeds.Method] (promoted),
// [G], [G.M], [I.M], [V], [K], [a.T], [a.T.Method],
// [b], [b.Func], [b.T], [*b.T], [b.T.Field], [b.T.Method].
func Resolved() {}

// Unresolved links in the current package.

// [T.Missing] // want `doc link .T.Missing. refers to unknown field or method T.Missing`
//
// [Missing.Method] // want `doc link .Missing.Method. refers to unknown type Missing`
//
// [V.Method] // want `doc link .V.Method. refers to V.Method, but V is not a type`
//
// [*a.Missing] // want `doc link .\*a.Missing. refers to unknown symbol Missing`
//
// [a.Missing] // want `doc link .a.Missing. refers to unknown symbol Missing`
func Unresolved() {}

// Unresolved links in an imported package.

// [b.Missing] // want `doc link .b.Missing. refers to unknown symbol b.Missing`
//
// [b.T.Missing] // want `doc link .b.T.Missing. refers to unknown field or method b.T.Missing`
//
// [b.Func.Missing] // want `doc link .b.Func.Missing. refers to b.Func.Missing, but Func is not a type`
func UnresolvedImported() {}

// Repeated links are each reported:
// see [T.Missing2] and, again, [T.Missing2]. // want `doc link .T.Missing2.` `doc link .T.Missing2.`
//
// [T.Missing2] // want `doc link .T.Missing2.`
func Repeated() {}

// Links into packages that are not imported are not checked:
// [fmt.Missing], [encoding/json.Missing], [example.com/d.Missing].
//
// Links whose symbols vary by platform are not checked: [syscall.EMISSING].
//
// Names without a dot, or in all caps, are often not meant as links,
// and are not checked: [Missing], [*Missing], [FT.SEARCH].
//
// Text that is not a doc link is not checked:
// x[T.Missing], [T.Missing]x, [T.missing], [T.Missing Text], and
// a [T.Missing] link that has a link definition.
//
// Nor is code:
//
//	[T.Missing]
//
// [T.Missing]: https://go.dev
func NotLinks() {}

// T is a type.
type T struct {
	// Field is a field; see [T.MissingFromField]. // want `unknown field or method T.MissingFromField`
	Field int
}

// Method is a method; see [T.MissingFromMethod]. // want `unknown field or method T.MissingFromMethod`
func (T) Method() {}

type Embeds struct{ T }

type G[P any] struct{}

func (G[P]) M() {}

type I interface {
	// M is a method; see [I.MissingFromInterface]. // want `unknown field or method I.MissingFromInterface`
	M()
}

// V is a variable; see [T.MissingFromVar]. // want `unknown field or method T.MissingFromVar`
var V int

const (
	// K is a constant; see [T.MissingFromConst]. // want `unknown field or method T.MissingFromConst`
	K = 1
)

func f() {
	// Comments that are not doc comments are not checked: [T.Missing].
}
