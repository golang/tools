// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package scannererr defines an analyzer for uses of bufio.Scanner
// in which the user has forgotten to check Scanner.Err.
//
// # Analyzer scannererr
//
// scannererr: report failure to check bufio.Scanner.Err
//
// This analyzer reports uses of bufio.Scanner in which the result of
// NewScanner is assigned to a local variable that is then used in a loop
// that calls Scanner.Scan, but lacks a final check of Scanner.Err,
// which is how I/O errors are reported.
//
// For example:
//
//	sc := bufio.NewScanner(os.Stdin) // error: "bufio.Scanner sc is used in Scan loop without final check of sc.Err()"
//	for sc.Scan() {
//		line := sc.Text()
//		use(line)
//	}
//	/* ...no use of sc.Err()... */
//
// To avoid false positives, the analyzer is silent if the scanner is
// passed into or out of the function or assigned somewhere other than a
// local variable.
//
// It is not this analyzer's goal to ensure proper handling of errors in
// all cases, but merely the simple mistakes where the user may have been
// oblivious to the existence of the Scanner.Err method.
//
// The analyzer ignores calls to bufio.NewScanner whose argument is an
// infallible memory-backed io.Reader such as strings.Reader or bytes.Buffer.
// (In such cases, Scan may yet fail if a token or line is too long for the
// scanner's internal buffer, but this is rare.)
//
// If you know that errors are impossible for a given scanner, you can
// suppress the diagnostic thus:
//
//	_ = sc.Err() // ignore error; neither reading nor scanning can fail
package scannererr
