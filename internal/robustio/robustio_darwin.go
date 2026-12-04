// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package robustio

import (
	"errors"
	"syscall"
)

const errFileNotFound = syscall.ENOENT

// isEphemeralError returns true if err may be resolved by waiting.
func isEphemeralError(err error) bool {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return errno == errFileNotFound
	}
	return false
}

func getErrno(err error) (uintptr, bool) {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return uintptr(errno), true
	}
	return 0, false
}
