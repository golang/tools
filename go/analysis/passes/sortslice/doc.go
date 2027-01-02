// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package sortslice defines an Analyzer that checks for calls
// to sort.Slice that do not use a slice type as first argument.
//
// # Analyzer sortslice
//
// sortslice: check the argument type of sort.Slice
//
// sort.Slice requires an argument of a slice type. Check that
// the interface{} value passed to sort.Slice is actually a slice.
package sortslice
