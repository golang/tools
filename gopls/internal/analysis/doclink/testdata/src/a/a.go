// Package a refers to [T] and [Missing]. // want `doc link .Missing. refers to unknown symbol Missing`
package a

import "b"

var _ = b.Func

// Resolved links are not reported:
// [T], [*T], [T.Field], [T.Method], [Embeds.Method] (promoted),
// [G], [G.M], [I.M], [V], [K], [a.T], [a.T.Method],
// [b], [b.Func], [b.T], [*b.T], [b.T.Field], [b.T.Method].
func Resolved() {}

// Unresolved links in the current package.

// [Missing] // want `doc link .Missing. refers to unknown symbol Missing`
//
// [T.Missing] // want `doc link .T.Missing. refers to unknown field or method T.Missing`
//
// [Missing.Method] // want `doc link .Missing.Method. refers to unknown type Missing`
//
// [V.Method] // want `doc link .V.Method. refers to V.Method, but V is not a type`
//
// [*Missing] // want `doc link .\*Missing. refers to unknown symbol Missing`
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
// see [Missing2] and, again, [Missing2]. // want `doc link .Missing2.` `doc link .Missing2.`
//
// [Missing2] // want `doc link .Missing2.`
func Repeated() {}

// Links into packages that are not imported are not checked:
// [fmt.Missing], [encoding/json.Missing], [example.com/d.Missing].
//
// Text that is not a doc link is not checked:
// x[Missing], [Missing]x, [missing], [Missing Text], and
// a [Missing] link that has a link definition.
//
// Nor is code:
//
//	[Missing]
//
// [Missing]: https://go.dev
func NotLinks() {}

// T is a type.
type T struct {
	// Field is a field; see [MissingFromField]. // want `unknown symbol MissingFromField`
	Field int
}

// Method is a method; see [MissingFromMethod]. // want `unknown symbol MissingFromMethod`
func (T) Method() {}

type Embeds struct{ T }

type G[P any] struct{}

func (G[P]) M() {}

type I interface {
	// M is a method; see [MissingFromInterface]. // want `unknown symbol MissingFromInterface`
	M()
}

// V is a variable; see [MissingFromVar]. // want `unknown symbol MissingFromVar`
var V int

const (
	// K is a constant; see [MissingFromConst]. // want `unknown symbol MissingFromConst`
	K = 1
)

func f() {
	// Comments that are not doc comments are not checked: [Missing].
}
