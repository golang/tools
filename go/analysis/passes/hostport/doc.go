// Copyright 2024 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package hostport defines an analyzer for calls to net.Dial with
// addresses of the form "%s:%d" or "%s:%s", which work only with IPv4.
//
// # Analyzer hostport
//
// hostport: check format of addresses passed to net.Dial
//
// This analyzer flags code that produce network address strings using
// fmt.Sprintf, as in this example:
//
//	addr := fmt.Sprintf("%s:%d", host, 12345) // "will not work with IPv6"
//	...
//	conn, err := net.Dial("tcp", addr)       // "when passed to dial here"
//
// The analyzer suggests a fix to use the correct approach, a call to
// net.JoinHostPort:
//
//	addr := net.JoinHostPort(host, "12345")
//	...
//	conn, err := net.Dial("tcp", addr)
//
// A similar diagnostic and fix are produced for a format string of "%s:%s".
package hostport
