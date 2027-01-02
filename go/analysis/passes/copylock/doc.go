// Copyright 2013 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package copylock defines an Analyzer that checks for locks
// erroneously passed by value.
//
// # Analyzer copylock
//
// copylock: check for locks erroneously passed by value
//
// Inadvertently copying a value containing a lock, such as sync.Mutex or
// sync.WaitGroup, may cause both copies to malfunction. Generally such
// values should be referred to through a pointer.
package copylock
