// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"errors"
	"slices"
	"testing"
)

func TestTargetSpecString(t *testing.T) {
	t.Parallel()

	querySpec := targetSpec{pkg: "example.com/a", query: "Foo"}
	if got, want := querySpec.String(), "Foo"; got != want {
		t.Errorf("querySpec.String() = %q, want %q", got, want)
	}

	var pos locationFlag
	if err := pos.Set("a.go:1:2"); err != nil {
		t.Errorf("pos.Set: %v", err)
		return
	}
	posSpec := targetSpec{pos: pos.span}
	if got, want := posSpec.String(), pos.String(); got != want {
		t.Errorf("posSpec.String() = %q, want %q", got, want)
	}
}

func TestParseTargets(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		pkg         string
		pos         string
		multi       bool
		extra       []string
		args        []string
		wantQueries []string // "" for position-only spec
		wantRest    []string
		wantErr     string
	}{
		// Single target, 0 extra args.
		{
			name:    "single/0-extra/missing",
			args:    nil,
			wantErr: "cmd expects 1 argument (target), or 0 arguments with -pos",
		},
		{
			name:        "single/0-extra/query",
			args:        []string{"pkg.Sym"},
			wantQueries: []string{"pkg.Sym"},
		},
		{
			name:        "single/0-extra/pkg-and-query",
			pkg:         "example.com/a",
			args:        []string{"Sym"},
			wantQueries: []string{"Sym"},
		},
		{
			name:        "single/0-extra/pos-only",
			pos:         "a.go:1:2",
			args:        nil,
			wantQueries: []string{""},
		},
		{
			name:        "single/0-extra/pos-and-query",
			pos:         "a.go",
			args:        []string{"Sym"},
			wantQueries: []string{"Sym"},
		},
		{
			name:    "single/0-extra/pos-too-many",
			pos:     "a.go:1:2",
			args:    []string{"a", "b"},
			wantErr: "cmd with -pos expects 0 or 1 argument (target)",
		},
		{
			name:    "single/0-extra/pos-no-coords",
			pos:     "a.go",
			args:    nil,
			wantErr: "-pos without a target symbol requires line:col or #offset coordinates",
		},
		{
			name:    "single/0-extra/pos-range",
			pos:     "a.go:1:1-2:1",
			args:    nil,
			wantErr: "-pos without a target symbol must be a single point, not a range",
		},
		{
			name:    "single/0-extra/pkg-and-pos",
			pkg:     "example.com/a",
			pos:     "a.go:1:2",
			args:    []string{"Sym"},
			wantErr: "cannot use -pkg with -pos",
		},

		// Single target, 1 extra arg.
		{
			name:    "single/1-extra/missing",
			extra:   []string{"extra"},
			args:    []string{"x"},
			wantErr: "cmd expects 2 arguments (target, extra), or 1 argument (extra) with -pos",
		},
		{
			name:        "single/1-extra/2-args",
			extra:       []string{"extra"},
			args:        []string{"Sym", "x"},
			wantQueries: []string{"Sym"},
			wantRest:    []string{"x"},
		},
		{
			name:    "single/1-extra/pos-0-args",
			pos:     "a.go:1:2",
			extra:   []string{"extra"},
			args:    nil,
			wantErr: "cmd with -pos expects 1 argument (extra) or 2 arguments (target, extra)",
		},
		{
			name:        "single/1-extra/pos-1-arg",
			pos:         "a.go:1:2",
			extra:       []string{"extra"},
			args:        []string{"x"},
			wantQueries: []string{""},
			wantRest:    []string{"x"},
		},

		// Single target, 2 extra args (covers plural formatting).
		{
			name:    "single/2-extra/missing",
			extra:   []string{"a", "b"},
			args:    []string{"only-one"},
			wantErr: "cmd expects 3 arguments (target, a, b), or 2 arguments (a, b) with -pos",
		},

		{
			name:    "multi/0-extra/0-args",
			multi:   true,
			args:    nil,
			wantErr: "cmd expects at least 1 argument (target(s)), or 0 arguments with -pos",
		},

		// Multi target, 1 extra arg.
		{
			name:    "multi/1-extra/missing",
			multi:   true,
			extra:   []string{"extra"},
			args:    []string{"x"},
			wantErr: "cmd expects at least 2 arguments (target(s), extra), or 1 argument (extra) with -pos",
		},
		{
			name:        "multi/1-extra/2-targets",
			multi:       true,
			extra:       []string{"extra"},
			args:        []string{"a.Foo", "a.Bar", "x"},
			wantQueries: []string{"a.Foo", "a.Bar"},
			wantRest:    []string{"x"},
		},
		{
			name:    "multi/1-extra/pos-0-args",
			pos:     "a.go:1:2",
			multi:   true,
			extra:   []string{"extra"},
			args:    nil,
			wantErr: "cmd with -pos expects at least 1 argument (extra)",
		},
		{
			name:        "multi/1-extra/pos-dest-only",
			pos:         "a.go:1:2",
			multi:       true,
			extra:       []string{"extra"},
			args:        []string{"x"},
			wantQueries: []string{""},
			wantRest:    []string{"x"},
		},
		{
			name:        "multi/1-extra/pos-multiple-targets",
			pos:         "a.go",
			multi:       true,
			extra:       []string{"extra"},
			args:        []string{"Foo", "Bar", "x"},
			wantQueries: []string{"Foo", "Bar"},
			wantRest:    []string{"x"},
		},
		{
			name:    "multi/1-extra/pos-point-multiple-targets",
			pos:     "a.go:1:2",
			multi:   true,
			extra:   []string{"extra"},
			args:    []string{"Foo", "Bar", "x"},
			wantErr: "-pos with multiple target arguments cannot be a single point; specify a file or range",
		},
		{
			name:    "multi/1-extra/pos-offset-point-multiple-targets",
			pos:     "a.go:#10",
			multi:   true,
			extra:   []string{"extra"},
			args:    []string{"Foo", "Bar", "x"},
			wantErr: "-pos with multiple target arguments cannot be a single point; specify a file or range",
		},
		{
			name:    "multi/1-extra/pkg-and-pos-point-multiple-targets",
			pkg:     "example.com/a",
			pos:     "a.go:1:2",
			multi:   true,
			extra:   []string{"extra"},
			args:    []string{"Foo", "Bar", "x"},
			wantErr: "cannot use -pkg with -pos",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			flags := TargetQueryFlags{Pkg: tc.pkg}
			if tc.pos != "" {
				if err := flags.Pos.Set(tc.pos); err != nil {
					t.Errorf("flags.Pos.Set(%q): %v", tc.pos, err)
					return
				}
			}

			var (
				specs []targetSpec
				rest  []string
				err   error
			)
			if tc.multi {
				specs, rest, err = flags.parseMultiTargetArgs("cmd", tc.args, tc.extra...)
			} else {
				var spec targetSpec
				spec, rest, err = flags.parseTargetArgs("cmd", tc.args, tc.extra...)
				if err == nil {
					specs = []targetSpec{spec}
				}
			}

			if tc.wantErr != "" {
				if err == nil {
					t.Errorf("got nil error, want %q", tc.wantErr)
					return
				}
				if _, ok := errors.AsType[commandLineError](err); !ok {
					t.Errorf("error %T is not commandLineError", err)
				}
				if err.Error() != tc.wantErr {
					t.Errorf("error = %q, want %q", err.Error(), tc.wantErr)
				}
				return
			}

			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}
			gotQueries := make([]string, len(specs))
			for i, s := range specs {
				gotQueries[i] = s.query
				if s.pkg != tc.pkg {
					t.Errorf("spec[%d].pkg = %q, want %q", i, s.pkg, tc.pkg)
				}
				if s.pos != flags.Pos.span {
					t.Errorf("spec[%d].pos = %v, want %v", i, s.pos, flags.Pos.span)
				}
				if s.query == "" && !s.pos.IsValid() {
					t.Errorf("spec[%d] has empty query and invalid pos", i)
				}
			}
			if !slices.Equal(gotQueries, tc.wantQueries) {
				t.Errorf("queries = %v, want %v", gotQueries, tc.wantQueries)
			}
			if !slices.Equal(rest, tc.wantRest) {
				t.Errorf("rest = %v, want %v", rest, tc.wantRest)
			}
		})
	}
}
