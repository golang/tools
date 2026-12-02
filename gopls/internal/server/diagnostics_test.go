// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package server

import (
	"testing"
	"time"
)

func TestDiagnosticsDelay(t *testing.T) {
	tests := []struct {
		name       string
		configured time.Duration
		cause      ModificationSource
		want       time.Duration
	}{
		{"open/default", time.Second, FromDidOpen, maxDidOpenDiagnosticsDelay},
		{"open/large", time.Hour, FromDidOpen, maxDidOpenDiagnosticsDelay},
		{"open/equal", maxDidOpenDiagnosticsDelay, FromDidOpen, maxDidOpenDiagnosticsDelay},
		{"open/smaller", 10 * time.Millisecond, FromDidOpen, 10 * time.Millisecond},
		{"open/zero", 0, FromDidOpen, 0},
		{"change/default", time.Second, FromDidChange, time.Second},
		{"save/default", time.Second, FromDidSave, time.Second},
		{"close/default", time.Second, FromDidClose, time.Second},
		{"watched/default", time.Second, FromDidChangeWatchedFiles, time.Second},
	}
	for _, tc := range tests {
		if got := diagnosticsDelay(tc.configured, tc.cause); got != tc.want {
			t.Errorf("%s: diagnosticsDelay(%v, %v) = %v, want %v", tc.name, tc.configured, tc.cause, got, tc.want)
		}
	}
}
