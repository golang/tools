// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Check that a value far above a single run does not cause a panic.

package main

import (
	"fmt"
	"math"
)

type Int64overflow int64

const (
	Minus1 Int64overflow = iota - 1
	Zero
)

func main() {
	ck(Minus1, "Minus1")
	ck(Zero, "Zero")
	ck(math.MaxInt64, "Int64overflow(9223372036854775807)")
	ck(math.MinInt64, "Int64overflow(-9223372036854775808)")
}

func ck(v Int64overflow, str string) {
	if fmt.Sprint(v) != str {
		panic("int64overflow.go: " + str)
	}
}
