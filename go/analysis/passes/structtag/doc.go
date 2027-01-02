// Copyright 2010 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package structtag defines an Analyzer that checks struct field tags
// are well formed.
//
// # Analyzer structtag
//
// structtag: check that struct field tags conform to reflect.StructTag.Get
//
// Also report certain struct tags (json, xml) used with unexported fields.
//
// Also report json and xml tags that set the name of a field when they
// were almost certainly meant to do something else: a tag such as
// "-,omitempty", which gives the field the name "-" instead of omitting
// it, and the tag "omitempty", which gives the field the name
// "omitempty" instead of setting that option.
package structtag
