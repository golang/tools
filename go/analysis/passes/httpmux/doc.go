// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package httpmux defines an Analyzer that reports uses of Go 1.22
// enhanced ServeMux patterns in modules that use older Go versions.
//
// # Analyzer httpmux
//
// httpmux: report using Go 1.22 enhanced ServeMux patterns in older Go versions
//
// The httpmux analysis is active for Go modules configured to run with Go 1.21 or
// earlier versions. It reports calls to net/http.ServeMux.Handle and HandleFunc
// methods whose patterns use features added in Go 1.22, like HTTP methods (such as
// "GET") and wildcards. (See https://pkg.go.dev/net/http#ServeMux for details.)
// Such patterns can be registered in older versions of Go, but will not behave as expected.
package httpmux
