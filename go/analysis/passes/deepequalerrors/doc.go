// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package deepequalerrors defines an Analyzer that checks for the use
// of reflect.DeepEqual with error values.
//
// # Analyzer deepequalerrors
//
// deepequalerrors: check for calls of reflect.DeepEqual on error values
//
// The deepequalerrors checker looks for calls of the form:
//
//	reflect.DeepEqual(err1, err2)
//
// where err1 and err2 are errors. Using reflect.DeepEqual to compare
// errors is discouraged.
package deepequalerrors
