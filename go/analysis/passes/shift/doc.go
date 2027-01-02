// Copyright 2014 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package shift defines an Analyzer that checks for shifts that exceed
// the width of an integer.
//
// # Analyzer shift
//
// shift: check for shifts that equal or exceed the width of the integer
package shift
