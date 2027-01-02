// Copyright 2021 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package misc

import (
	"testing"

	"golang.org/x/tools/gopls/internal/protocol"
	. "golang.org/x/tools/gopls/internal/test/integration"
)

// Test for golang/go#49125
func TestCallHierarchy_Issue49125(t *testing.T) {
	const files = `
-- go.mod --
module mod.com

go 1.12
-- p.go --
package pkg
`
	// TODO(rfindley): this could probably just be a marker test.
	Run(t, files, func(t *testing.T, env *Env) {
		env.OpenFile("p.go")
		loc := env.RegexpSearch("p.go", "pkg")

		var params protocol.CallHierarchyPrepareParams
		params.TextDocument.URI = loc.URI
		params.Position = loc.Range.Start

		// Check that this doesn't panic.
		env.Editor.Server.PrepareCallHierarchy(env.Ctx, &params)
	})
}

func TestOutgoingCallsCrossPackage(t *testing.T) {
	const files = `
-- go.mod --
module mod.com

go 1.18
-- a/a.go --
package a

func Helper() {}

func Target() {
	Helper()
}
-- b/b.go --
package b

import "mod.com/a"

func Caller() {
	a.Target()
}
`
	Run(t, files, func(t *testing.T, env *Env) {
		// Query OutgoingCalls at the cross-package reference a.Target() in b/b.go
		// without opening a/a.go, so declPkg != pkg.
		env.OpenFile("b/b.go")
		loc := env.RegexpSearch("b/b.go", `a\.(Target)`)
		calls, err := env.Editor.Server.OutgoingCalls(env.Ctx, &protocol.CallHierarchyOutgoingCallsParams{
			Item: protocol.CallHierarchyItem{
				URI:   loc.URI,
				Range: loc.Range,
			},
		})
		if err != nil {
			t.Fatalf("OutgoingCalls failed: %v", err)
		}
		if len(calls) != 1 || calls[0].To.Name != "Helper" {
			t.Fatalf("OutgoingCalls = %+v, want single call to Helper", calls)
		}
	})
}
