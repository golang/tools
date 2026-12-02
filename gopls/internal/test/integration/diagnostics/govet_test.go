// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package diagnostics

import (
	"testing"

	. "golang.org/x/tools/gopls/internal/test/integration"
)

func TestGoVetDiagnostics(t *testing.T) {
	t.Parallel()
	const files = `
-- go.mod --
module example.com/m

go 1.24
-- go.vet --
disable . "printf"
enable bad example.com/m/check.A
-- pkg/pkg.go --
package pkg
`
	Run(t, files, func(t *testing.T, env *Env) {
		// Unopened go.vet files should be diagnosed on initial load.
		env.OnceMet(
			InitialWorkspaceLoad,
			Diagnostics(env.AtRegexp("go.vet", "enable bad")),
		)

		// Editing an open go.vet buffer should update diagnostics, and closing
		// it should revert to diagnosing the on-disk file.
		env.OpenFile("go.vet")
		env.SetBufferContent("go.vet", "enable . example.com/m/check.A\n")
		env.AfterChange(
			NoDiagnostics(ForFile("go.vet")),
		)
		env.CloseBuffer("go.vet")
		env.AfterChange(
			Diagnostics(env.AtRegexp("go.vet", "enable bad")),
		)

		// Creating a new go.vet file on disk should trigger diagnosis.
		env.WriteWorkspaceFile("pkg/go.vet", "enable bad example.com/m/check.A\n")
		env.AfterChange(
			Diagnostics(ForFile("pkg/go.vet")),
		)

		// Fixing the file on disk should clear its diagnostic.
		env.WriteWorkspaceFile("pkg/go.vet", "enable . example.com/m/check.A\n")
		env.AfterChange(
			NoDiagnostics(ForFile("pkg/go.vet")),
		)

		// Deleting a go.vet file on disk should clear its diagnostic.
		env.RemoveWorkspaceFile("go.vet")
		env.AfterChange(
			NoDiagnostics(ForFile("go.vet")),
		)
	})
}
