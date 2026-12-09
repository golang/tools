// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package doclink defines an Analyzer that reports doc links that do
// not refer to any declaration.
//
// # Analyzer doclink
//
// doclink: report doc links that refer to unknown symbols
//
// A doc comment may refer to a declaration using a [doc link], such
// as [fmt.Println] or [bytes.Buffer.Write]. When the named symbol does
// not exist, for example because of a typo or because the symbol was
// renamed or removed, documentation tools render the link as plain
// text or as a link to a missing anchor, and the mistake can go
// unnoticed.
//
// This analyzer reports doc links in the doc comments of
// package-level declarations, struct fields, and interface methods
// that name a symbol, field, or method that does not exist. For
// example, it reports the link in this comment because package
// path/filepath has no symbol named IsLocl:
//
//	import "path/filepath"
//
//	// Open opens the named file, which must be local
//	// (see [filepath.IsLocl]).
//	func Open(name string) (*File, error)
//
// Only links that contain a dot, like the two above, are checked. A
// single name in brackets is often not meant as a link, and neither
// is a name in all caps such as [FT.SEARCH].
//
// Links are interpreted as in go/doc: a link to a package or to a
// symbol in a package is resolved using the imports of the current
// package. Links into packages that the current package does not
// import, such as [encoding/json.Marshal] in a package that does not
// import encoding/json, are not checked. Nor are links into package
// syscall and golang.org/x/sys, whose symbols vary by platform.
// Test files and generated files are not checked either.
//
// [doc link]: https://go.dev/doc/comment#doclinks
package doclink
