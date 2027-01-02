// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// go:build ignore

package testdata

type I interface {
	Foo()
}

type A struct{}

func (a A) Foo() {}

type F func()
type G func()

func f() {}
func g() {}

func CommaOk() {
	c := make(chan F, 1)
	c <- f
	x, _ := <-c
	x()
}

func Range() {
	c := make(chan G, 1)
	c <- g
	close(c)
	for y := range c {
		y()
	}
}

func Interface() {
	c := make(chan I, 1)
	c <- A{}
	if i, ok := <-c; ok {
		i.Foo()
	}
}

// WANT:
// CommaOk: t3() -> f
// Range: t5() -> g
// Interface: invoke t3.Foo() -> A.Foo
