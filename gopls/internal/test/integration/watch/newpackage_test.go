// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package watch

import (
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"golang.org/x/tools/gopls/internal/protocol"
	. "golang.org/x/tools/gopls/internal/test/integration"
)

// The tests in this file check that a package created on disk, in a
// directory in which gopls knows no package, is loaded from its file-change
// event alone (golang/go#83278). They never open a file of a new package,
// as that would load it.

// newPackageFiles is a module whose package a is used by the packages that
// the tests create. Package barrier is reserved for expectLoads.
const newPackageFiles = `
-- go.mod --
module mod.com

go 1.21

ignore ./ignored
-- a/a.go --
package a

func A() int { return 0 }
-- barrier/barrier.go --
package barrier
-- old/old.go --
package old
`

// userOfA is the source of a package that calls a.A and declares an unused
// variable x.
const userOfA = "package p\n\nimport \"mod.com/a\"\n\nfunc _() {\n\tvar x int\n\t_ = a.A()\n}\n"

// usersOfA returns the sorted files that refer to a.A, according to a
// references request. The file a/a.go must be open.
func usersOfA(env *Env) []string {
	var files []string
	for _, loc := range env.References(env.RegexpSearch("a/a.go", "A")) {
		files = append(files, env.Sandbox.Workdir.URIToPath(loc.URI))
	}
	slices.Sort(files)
	return slices.Compact(files)
}

// loadOf returns a regular expression that matches the log of a load whose
// query includes the directory dir followed by the package paths. Like
// TestReloadOnlyOnce, it depends on the structure of the log message. A
// query is sorted, and a directory sorts before a package path.
func loadOf(env *Env, dir string, pkgPaths ...string) string {
	dir = env.Sandbox.Workdir.AbsPath(dir) + string(filepath.Separator)
	re := `(?i)packages\.Load #\d+(.|\n)*query=\[([^\]]* )?` + regexp.QuoteMeta(dir)
	for _, pkgPath := range pkgPaths {
		re += ` ([^\]]* )?` + regexp.QuoteMeta(pkgPath)
	}
	return re + `[\] ]`
}

// expectLoads checks that, of the loads so far, exactly loads[re] have a
// log that matches re, and none of them failed. The file a/a.go must be
// open, and a test may call expectLoads once.
//
// Logs are asynchronous to other messages, so LogMatching does not go with
// OnceMet, but they arrive in order (golang/go#61216). expectLoads
// therefore changes package barrier, which nothing else changes, and makes
// a request that awaits its reload. Once the log of that load has arrived,
// so have the logs of all loads before it.
func expectLoads(env *Env, loads map[string]int) {
	env.TB.Helper()
	env.WriteWorkspaceFile("barrier/b.go", "package barrier\n")
	env.References(env.RegexpSearch("a/a.go", "A"))
	const barrier = `packages\.Load #\d+(.|\n)*query=\[[^\]]*barrier[\] ]`
	var counts []Expectation
	for re, n := range loads {
		counts = append(counts, LogMatching(protocol.Info, re, n, false), LogMatching(protocol.Error, re, 0, false))
	}
	env.Await(OnceMet(LogMatching(protocol.Info, barrier, 1, true), AllOf(counts...)))
}

// A package created in a new directory is loaded, once, by the load that
// reloads the invalidated packages. The directory of a known package is
// not loaded.
func TestNewPackage(t *testing.T) {
	Run(t, newPackageFiles, func(t *testing.T, env *Env) {
		env.OpenFile("a/a.go")
		env.AfterChange()

		env.WriteWorkspaceFiles(map[string]string{
			"c/c.go":     userOfA,
			"old/new.go": "package old\n",
		})
		env.AfterChange(
			Diagnostics(env.AtRegexp("c/c.go", "x int")),
		)
		if got, want := usersOfA(env), []string{"a/a.go", "c/c.go"}; !slices.Equal(got, want) {
			t.Errorf("references to a.A are in %v, want %v", got, want)
		}
		expectLoads(env, map[string]int{
			loadOf(env, "c", "mod.com/old"): 1, // with the invalidated package
			loadOf(env, "c"):                1, // and not by the reload of expectLoads
			loadOf(env, "old"):              0,
		})
	})
}

// A new directory that go list or the directory filters exclude from the
// workspace is not loaded, and does not prevent the load of a package
// created with it.
func TestNewPackage_NotInWorkspace(t *testing.T) {
	const files = newPackageFiles + `
-- nested/go.mod --
module mod.com/nested

go 1.21
`
	notLoaded := []string{
		"_tools/p",   // ignored by go list
		"ignored/p",  // ignored by a directive of go.mod
		"nested/p",   // in a module that is not in the workspace
		"excluded/p", // excluded by a directory filter
		"x/gen",      // a directory whose files a filter excludes
	}
	WithOptions(
		Settings{"directoryFilters": []string{"-excluded", "-**/gen/**"}},
	).Run(t, files, func(t *testing.T, env *Env) {
		env.OpenFile("a/a.go")
		env.AfterChange()

		batch := map[string]string{"ok/p.go": userOfA}
		for _, dir := range notLoaded {
			batch[dir+"/p.go"] = userOfA
		}
		env.WriteWorkspaceFiles(batch)
		env.AfterChange(
			Diagnostics(env.AtRegexp("ok/p.go", "x int")),
		)
		loads := make(map[string]int)
		for _, dir := range notLoaded {
			loads[loadOf(env, dir)] = 0
		}
		expectLoads(env, loads)
	})
}

// A new package in the second module of a go.work workspace is loaded, also
// when that module lies below a directory that go list would ignore in the
// first module. gopls does not diagnose a package below such a directory,
// so the test checks references only.
func TestNewPackage_GoWork(t *testing.T) {
	const files = newPackageFiles + `
-- go.work --
go 1.21

use .
use ./_examples/modb
-- _examples/modb/go.mod --
module modb.com

go 1.21
-- _examples/modb/b/b.go --
package b
`
	Run(t, files, func(t *testing.T, env *Env) {
		env.OpenFile("a/a.go")
		env.AfterChange()

		env.WriteWorkspaceFile("_examples/modb/c/c.go", userOfA)
		env.AfterChange()
		want := []string{"_examples/modb/c/c.go", "a/a.go"}
		if got := usersOfA(env); !slices.Equal(got, want) {
			t.Errorf("references to a.A are in %v, want %v", got, want)
		}
	})
}
