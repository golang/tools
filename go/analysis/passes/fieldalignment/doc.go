// Copyright 2020 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package fieldalignment defines an Analyzer that detects structs that would use less
// memory if their fields were sorted.
//
// # Analyzer fieldalignment
//
// fieldalignment: find structs that would use less memory if their fields were sorted
//
// This analyzer finds structs that can be rearranged to use less memory, and provides
// a suggested edit with the most compact order.
//
// Note that there are two different diagnostics reported. One checks struct size,
// and the other reports "pointer bytes" used. Pointer bytes is how many bytes of the
// object that the garbage collector has to potentially scan for pointers, for example:
//
//	struct { uint32; string }
//
// have 16 pointer bytes because the garbage collector has to scan up through the string's
// inner pointer.
//
//	struct { string; *uint32 }
//
// has 24 pointer bytes because it has to scan further through the *uint32.
//
//	struct { string; uint32 }
//
// has 8 because it can stop immediately after the string pointer.
//
// Be aware that the most compact order is not always the most efficient.
// In rare cases it may cause two variables each updated by its own goroutine
// to occupy the same CPU cache line, inducing a form of memory contention
// known as "false sharing" that slows down both goroutines.
//
// Unlike most analyzers, which report likely mistakes, the diagnostics
// produced by fieldanalyzer very rarely indicate a significant problem,
// so the analyzer is not included in typical suites such as vet or
// gopls. Use this standalone command to run it on your code:
//
//	$ go install golang.org/x/tools/go/analysis/passes/fieldalignment/cmd/fieldalignment@latest
//	$ fieldalignment [packages]
package fieldalignment
