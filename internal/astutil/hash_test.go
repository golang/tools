// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package astutil_test

import (
	"bytes"
	"go/ast"
	"testing"

	"golang.org/x/tools/internal/astutil"
)

func TestDeepHash(t *testing.T) {
	// This test reproduces a bug in DeepHash that was encountered during work on
	// the inliner.
	//
	// TODO(rfindley): consider replacing this with a fuzz test.
	id := &ast.Ident{
		NamePos: 2,
		Name:    "t",
	}
	c := &ast.CallExpr{
		Fun: id,
	}
	h1 := astutil.DeepHash(c)
	id.NamePos = 1
	h2 := astutil.DeepHash(c)
	if bytes.Equal(h1, h2) {
		t.Fatal("bad")
	}
}
