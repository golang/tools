// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package directive defines an Analyzer that checks known Go toolchain directives.
//
// # Analyzer directive
//
// directive: check Go toolchain directives such as //go:debug
//
// This analyzer checks for problems with known Go toolchain directives
// in all Go source files in a package directory, even those excluded by
// //go:build constraints, and all non-Go source files too.
//
// For //go:debug (see https://go.dev/doc/godebug), the analyzer checks
// that the directives are placed only in Go source files, only above the
// package comment, and only in package main or *_test.go files.
//
// Support for other known directives may be added in the future.
//
// This analyzer does not check //go:build, which is handled by the
// buildtag analyzer.
package directive
