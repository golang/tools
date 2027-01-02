// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file contains tests of the check for json and xml tags that
// set the name of a field when they were almost certainly meant to do
// something else. See go.dev/issue/74376.

package a

import "encoding/xml"

type JSONDash struct {
	Omitted int `json:"-"`  // ok: the field is omitted
	Dash    int `json:"-,"` // ok: the documented way to name a field "-"
}

type JSONDashOmitempty struct {
	A int `json:"-,omitempty"` // want "struct field A has json tag `-,omitempty`, which names the field \"-\" rather than omitting it"
}

type JSONDashString struct {
	A int `json:"-,string"` // want "struct field A has json tag `-,string`, which names the field \"-\" rather than omitting it"
}

type JSONDashOptions struct {
	A int `json:"-,omitempty,string"` // want "struct field A has json tag `-,omitempty,string`, which names the field \"-\" rather than omitting it"
}

type JSONDashEmbedded struct {
	AnonymousJSON `json:"-,omitempty"` // want "struct field AnonymousJSON has json tag `-,omitempty`, which names the field \"-\" rather than omitting it"
}

type JSONDashEmbeddedPointer struct {
	*AnonymousJSON `json:"-,omitempty"` // want "struct field AnonymousJSON has json tag `-,omitempty`, which names the field \"-\" rather than omitting it"
}

type JSONDashEmbeddedUnexported struct {
	unexp `json:"-,omitempty"` // want "struct field unexp has json tag `-,omitempty`, which names the field \"-\" rather than omitting it"
}

type JSONDashEmbeddedUnexportedPointer struct {
	*unexp `json:"-,omitempty"` // want "struct field unexp has json tag `-,omitempty`, which names the field \"-\" rather than omitting it"
}

type unexpInt int

type JSONDashEmbeddedUnexportedInt struct {
	unexpInt `json:"-,omitempty"` // ok: encoding/json ignores the field
}

type JSONDashEmbeddedUnexportedIntPointer struct {
	*unexpInt `json:"-,omitempty"` // ok: encoding/json ignores the field
}

type JSONDashUnexported struct {
	a int `json:"-,omitempty"` // want "struct field a has json tag but is not exported"
}

type JSONDashRepeated struct {
	A int `json:"-,omitempty"` // want "struct field A has json tag `-,omitempty`, which names the field \"-\" rather than omitting it"
	B int `json:"-,omitempty"` // want "struct field B has json tag `-,omitempty`, which names the field \"-\" rather than omitting it" "struct field B repeats json tag \"-\" also at tagname.go:61"
}

type JSONDashTwoNames struct {
	A, B int `json:"-,omitempty"` // want "struct field A has json tag `-,omitempty`, which names the field \"-\" rather than omitting it" "struct field B has json tag `-,omitempty`, which names the field \"-\" rather than omitting it" "struct field B repeats json tag \"-\" also at tagname.go:66"
}

type JSONDashOtherKeys struct {
	A int `yaml:"-,omitempty" bson:"-,omitempty"` // ok: only json and xml tags are checked
	B int `json:"b" yaml:"-,omitempty"`           // ok
}

type JSONDashAfterOtherKey struct {
	A int `yaml:"-,omitempty" json:"-,omitempty"` // want "struct field A has json tag `-,omitempty`, which names the field \"-\" rather than omitting it"
}

type JSONDashAfterSimilarKey struct {
	A int `jjson:"-,omitempty" json:"-,string"` // want "struct field A has json tag `-,string`, which names the field \"-\" rather than omitting it"
}

type JSONDashInterpreted struct {
	A int "json:\"-,omitempty\"" // want "struct field A has json tag `-,omitempty`, which names the field \"-\" rather than omitting it"
}

type JSONDashEscaped struct {
	A int `json:"-\u002comitempty"` // want "struct field A has json tag `-,omitempty`, which names the field \"-\" rather than omitting it"
}

// The diagnostic is reported on the tag, not on the name of the field.
type JSONDashMultiline struct {
	A struct {
		X int
	} `json:"-,omitempty"` // want "struct field A has json tag `-,omitempty`, which names the field \"-\" rather than omitting it"
}

type JSONOmitempty struct {
	A int `json:"omitempty"`   // want "struct field A has json tag `omitempty`, which names the field \"omitempty\" rather than setting the option"
	B int `json:",omitempty"`  // ok
	C int `json:"c,omitempty"` // ok
	D int `json:"Omitempty"`   // ok: not the name of the option
	E int `json:"omitzero"`    // not reported: only omitempty is checked
}

type JSONOmitemptyOptions struct {
	A int `json:"omitempty,string"` // want "struct field A has json tag `omitempty,string`, which names the field \"omitempty\" rather than setting the option"
}

type JSONOmitemptyName struct {
	A int `json:"omitempty,"` // ok: the comma says that omitempty is the name
}

type JSONOmitemptyNameAndOption struct {
	A int `json:"omitempty,omitempty"` // ok: the name, and the option too
}

type JSONOmitemptyNameAndOptions struct {
	A int `json:"omitempty,string,omitempty"` // ok
}

type JSONOmitemptyField struct {
	OmitEmpty bool `json:"omitempty"` // ok: the tag is the name of the field
}

type JSONOmitemptyFieldUnderscore struct {
	Omit_Empty bool `json:"omitempty"` // ok: the tag is the name of the field
}

type JSONOmitemptyFieldLonger struct {
	OmitEmptyFlag bool `json:"omitempty"` // want "struct field OmitEmptyFlag has json tag `omitempty`, which names the field \"omitempty\" rather than setting the option"
}

type JSONOmitemptyEmbedded struct {
	AnonymousJSON `json:"omitempty"` // want "struct field AnonymousJSON has json tag `omitempty`, which names the field \"omitempty\" rather than setting the option"
}

type JSONOmitemptyEmbeddedUnexported struct {
	unexp `json:"omitempty"` // want "struct field unexp has json tag `omitempty`, which names the field \"omitempty\" rather than setting the option"
}

type JSONOmitemptyEmbeddedUnexportedInt struct {
	unexpInt `json:"omitempty"` // ok: encoding/json ignores the field
}

type JSONOmitemptyUnexported struct {
	a int `json:"omitempty"` // want "struct field a has json tag but is not exported"
}

type XMLDash struct {
	Omitted int `xml:"-"`  // ok: the field is omitted
	Dash    int `xml:"-,"` // ok, by analogy with json
}

type XMLDashOptions struct {
	A int `xml:"-,omitempty"` // want "struct field A has xml tag `-,omitempty`, which names the field \"-\" rather than omitting it"
	B int `xml:"-,attr"`      // want "struct field B has xml tag `-,attr`, which names the field \"-\" rather than omitting it"
}

type XMLDashEmbedded struct {
	AnonymousXML `xml:"-,omitempty"` // ok: encoding/xml ignores the name of an embedded struct
}

type XMLDashEmbeddedPointer struct {
	*AnonymousXML `xml:"-,omitempty"` // ok: encoding/xml ignores the name of an embedded struct
}

type XMLDashUnexported struct {
	a int `xml:"-,omitempty"` // want "struct field a has xml tag but is not exported"
}

type XMLOmitempty struct {
	A int `xml:"omitempty"`      // want "struct field A has xml tag `omitempty`, which names the field \"omitempty\" rather than setting the option"
	B int `xml:",omitempty"`     // ok
	C int `xml:"c,omitempty"`    // ok
	D int `xml:"omitempty,attr"` // want "struct field D has xml tag `omitempty,attr`, which names the field \"omitempty\" rather than setting the option"
}

type XMLOmitemptyComma struct {
	A int `xml:"omitempty,"` // ok: the comma says that omitempty is the name
}

type XMLOmitemptyNameAndOption struct {
	A int `xml:"omitempty,attr,omitempty"` // ok: the name, and the option too
}

type XMLOmitemptyField struct {
	OmitEmpty bool `xml:"omitempty"` // ok: the tag is the name of the field
}

type XMLOmitemptyName struct {
	XMLName xml.Name `xml:"omitempty"` // ok: the tag of XMLName is always a name
	A       int      `xml:"a"`
}

type XMLOmitemptyEmbedded struct {
	AnonymousXML `xml:"omitempty"` // ok: encoding/xml ignores the name of an embedded struct
}

type JSONAndXML struct {
	A int `json:"-,omitempty" xml:"omitempty"` // want "struct field A has json tag `-,omitempty`, which names the field \"-\" rather than omitting it" "struct field A has xml tag `omitempty`, which names the field \"omitempty\" rather than setting the option"
}
