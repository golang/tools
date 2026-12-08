// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package checker_test

import (
	"errors"
	"go/types"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/internal/testenv"
)

// TestFactEncoding tests the fact encoding sanity check: a call to
// Pass.Export{Object,Package}Fact with a fact that cannot be
// serialized deterministically promptly results in a panic, unless
// the fact type opts out by returning errors.ErrUnsupported from its
// GobEncode or MarshalBinary method.
func TestFactEncoding(t *testing.T) {
	testenv.NeedsGoPackages(t)
	testenv.RedirectStderr(t) // log.Panicf also logs its message

	// Load the errors package and its dependencies.
	cfg := &packages.Config{Mode: packages.LoadAllSyntax}
	initial, err := packages.Load(cfg, "errors")
	if err != nil {
		t.Fatal(err)
	}
	opts := &checker.Options{SanityCheck: true}

	// Each export of a bad fact panics.
	for _, test := range []struct {
		name    string
		fact    func(*types.Func) analysis.Fact
		pkgFact bool   // export a package fact, not an object fact
		want    string // regexp matching panic value
	}{
		{
			"unserializable object fact",
			func(fn *types.Func) analysis.Fact { return &badFact{fn} },
			false,
			`^\*checker_test\.badFact fact on func errors\.New\(text string\) error cannot be serialized \(gob: type types\.Func has no exported fields\)\. ` +
				`This sanity check can be bypassed by adding a \(\*checker_test\.badFact\)\.GobEncode method that returns errors\.ErrUnsupported`,
		},
		{
			"unserializable package fact",
			func(fn *types.Func) analysis.Fact { return &badFact{fn} },
			true,
			`^\*checker_test\.badFact fact on package errors \("errors"\) cannot be serialized`,
		},
		{
			"failing MarshalBinary",
			func(fn *types.Func) analysis.Fact { return &badMarshalFact{fn} },
			false,
			`cannot be serialized \(oops\)\. .*\(\*checker_test\.badMarshalFact\)\.MarshalBinary method`,
		},
		{
			"nondeterministic",
			func(fn *types.Func) analysis.Fact { return &nondetFact{fn} },
			false,
			`^\*checker_test\.nondetFact fact on func errors\.New\(text string\) error has non-deterministic encoding\. ` +
				`This sanity check can be bypassed by adding a \(\*checker_test\.nondetFact\)\.GobEncode method that returns errors\.ErrUnsupported`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			reached := false
			a := &analysis.Analyzer{
				Name:      "a",
				Doc:       "doc",
				FactTypes: []analysis.Fact{test.fact(nil)},
				Run: func(pass *analysis.Pass) (any, error) {
					if pass.Pkg.Path() != "errors" {
						return nil, nil // ignore dependencies
					}
					reached = true
					fn := pass.Pkg.Scope().Lookup("New").(*types.Func)
					panics(t, test.want, func() {
						if test.pkgFact {
							pass.ExportPackageFact(test.fact(fn))
						} else {
							pass.ExportObjectFact(fn, test.fact(fn))
						}
					})
					return nil, nil
				},
			}
			if _, err := checker.Analyze([]*analysis.Analyzer{a}, initial, opts); err != nil {
				t.Fatalf("Analyze failed: %v", err)
			}
			if !reached {
				t.Error("analyzer was never invoked")
			}
		})
	}

	// Facts that opt out of the check are exported without panic,
	// and propagated to importing packages.
	for _, test := range []struct {
		name string
		fact func(*types.Package) analysis.Fact
		pkg  func(analysis.Fact) *types.Package
	}{
		{
			"opt out via GobEncode",
			func(pkg *types.Package) analysis.Fact { return &optOutGobFact{pkg} },
			func(fact analysis.Fact) *types.Package { return fact.(*optOutGobFact).Pkg },
		},
		{
			"opt out via MarshalBinary",
			func(pkg *types.Package) analysis.Fact { return &optOutMarshalFact{pkg} },
			func(fact analysis.Fact) *types.Package { return fact.(*optOutMarshalFact).Pkg },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			reached := false
			a := &analysis.Analyzer{
				Name:      "a",
				Doc:       "doc",
				FactTypes: []analysis.Fact{test.fact(nil)},
				Run: func(pass *analysis.Pass) (any, error) {
					if pass.Pkg.Path() == "errors" {
						reached = true
					}
					// Each import must have a fact that refers to it.
					for _, imp := range pass.Pkg.Imports() {
						fact := test.fact(nil)
						if !pass.ImportPackageFact(imp, fact) {
							t.Errorf("%s: no fact for import %s", pass.Pkg.Path(), imp.Path())
						} else if got := test.pkg(fact); got != imp {
							t.Errorf("%s: fact for import %s refers to %v", pass.Pkg.Path(), imp.Path(), got)
						}
					}
					pass.ExportPackageFact(test.fact(pass.Pkg))
					return nil, nil
				},
			}
			graph, err := checker.Analyze([]*analysis.Analyzer{a}, initial, opts)
			if err != nil {
				t.Fatalf("Analyze failed: %v", err)
			}
			for act := range graph.All() {
				if act.Err != nil {
					t.Errorf("%s: %v", act, act.Err)
				}
			}
			if !reached {
				t.Error("analyzer was never invoked")
			}
		})
	}
}

// badFact cannot be gob-encoded: types.Func has no exported fields.
type badFact struct{ Fn *types.Func }

func (*badFact) AFact() {}

// badMarshalFact has a MarshalBinary method that fails.
type badMarshalFact struct{ Fn *types.Func }

func (*badMarshalFact) AFact()                         {}
func (*badMarshalFact) MarshalBinary() ([]byte, error) { return nil, errors.New("oops") }

// nondetFact has a nondeterministic encoding.
type nondetFact struct{ Fn *types.Func }

var nondetCounter byte

func (*nondetFact) AFact()                      {}
func (*nondetFact) GobEncode() ([]byte, error)  { nondetCounter++; return []byte{nondetCounter}, nil }
func (*nondetFact) GobDecode(data []byte) error { return nil }

// optOutGobFact declares itself unserializable using GobEncode.
type optOutGobFact struct{ Pkg *types.Package }

func (*optOutGobFact) AFact()                     {}
func (*optOutGobFact) GobEncode() ([]byte, error) { return nil, errors.ErrUnsupported }

// optOutMarshalFact declares itself unserializable using MarshalBinary.
type optOutMarshalFact struct{ Pkg *types.Package }

func (*optOutMarshalFact) AFact()                         {}
func (*optOutMarshalFact) MarshalBinary() ([]byte, error) { return nil, errors.ErrUnsupported }
