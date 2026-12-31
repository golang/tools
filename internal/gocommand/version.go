// Copyright 2020 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gocommand

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
)

// goVersionRx matches the language version in the value of GOVERSION,
// such as "go1.27.5" or "go1.28-devel_79b1dcbf0c".
var goVersionRx = regexp.MustCompile(`\bgo1\.(\d+)`)

// GoVersion reports the minor version number of the go command that
// runs in the invocation's directory. If the go command on the PATH
// switches to another toolchain because of the go or toolchain line in
// go.{work,mod}, that is the version of the selected toolchain.
//
// Note that this may be higher than the version of the go tool used
// to build this application, and thus the versions of the standard
// go/{scanner,parser,ast,types} packages that are linked into it.
// In that case, callers should either downgrade to the version of
// go used to build the application, or report an error that the
// application is too old to use the go command on the PATH.
func GoVersion(ctx context.Context, inv Invocation, r *Runner) (int, error) {
	// Unlike go list, go env doesn't load the main module,
	// so it is immune to most errors in go.{work,mod}.
	inv.Verb = "env"
	inv.Args = []string{"GOVERSION"}

	stdout, err := r.Run(ctx, inv)
	if err != nil {
		return 0, err
	}
	m := goVersionRx.FindStringSubmatch(stdout.String())
	if m == nil {
		return 0, fmt.Errorf("bad GOVERSION output: %q", stdout)
	}
	return strconv.Atoi(m[1])
}

// GoVersionOutput returns the complete output of the go version command.
func GoVersionOutput(ctx context.Context, inv Invocation, r *Runner) (string, error) {
	inv.Verb = "version"
	goVersion, err := r.Run(ctx, inv)
	if err != nil {
		return "", err
	}
	return goVersion.String(), nil
}

// ParseGoVersionOutput extracts the Go version string
// from the output of the "go version" command.
// Given an unrecognized form, it returns an empty string.
func ParseGoVersionOutput(data string) string {
	re := regexp.MustCompile(`^go version (go\S+|devel \S+)`)
	m := re.FindStringSubmatch(data)
	if len(m) != 2 {
		return "" // unrecognized version
	}
	return m[1]
}
