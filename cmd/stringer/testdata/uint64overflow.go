// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Check that a single run whose lowest value does not fit in int compiles.

package main

import "fmt"

type Uint64overflow uint64

const (
	Big0 Uint64overflow = 1<<64 - 2 + iota
	Big1
)

func main() {
	ck(Big0, "Big0")
	ck(Big1, "Big1")
	ck(0, "Uint64overflow(0)")
}

func ck(v Uint64overflow, str string) {
	if fmt.Sprint(v) != str {
		panic("uint64overflow.go: " + str)
	}
}
