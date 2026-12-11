// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package watch

import (
	"testing"

	. "golang.org/x/tools/gopls/internal/test/integration"
)

// TestNewPackage checks that a package created on disk, in a directory in
// which gopls knows no package, is loaded with its test files from the
// file-change events alone, without opening one of its files
// (golang/go#83278).
func TestNewPackage(t *testing.T) {
	const files = `
-- go.mod --
module mod.com

go 1.21
-- a/a.go --
package a
`
	Run(t, files, func(t *testing.T, env *Env) {
		env.WriteWorkspaceFiles(map[string]string{
			"c/c.go":      "package c\n",
			"c/c_test.go": "package c\n\nfunc _() {\n\tvar x int\n}\n",
		})
		env.AfterChange(
			Diagnostics(env.AtRegexp("c/c_test.go", "x int")),
		)
	})
}
