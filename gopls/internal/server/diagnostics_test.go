// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package server

import (
	"context"
	"testing"
	"time"

	"golang.org/x/tools/gopls/internal/cache"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/settings"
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

type diagClient struct {
	mockClient
	published []*protocol.PublishDiagnosticsParams
}

func (c *diagClient) PublishDiagnostics(_ context.Context, params *protocol.PublishDiagnosticsParams) error {
	c.published = append(c.published, params)
	return nil
}

func TestEmptyURIDiagnosticsIgnored(t *testing.T) {
	ctx := t.Context()
	client := &diagClient{}
	session := cache.NewSession(ctx, cache.New(nil))
	t.Cleanup(func() { session.Shutdown(context.Background()) })
	s := New(session, client, settings.DefaultOptions()).(*server)

	hasEmptyDiag := func() bool {
		s.diagnosticsMu.Lock()
		defer s.diagnosticsMu.Unlock()
		_, ok := s.diagnostics[""]
		return ok
	}

	s.mustPublishDiagnostics("")
	if hasEmptyDiag() {
		t.Fatal(`mustPublishDiagnostics("") populated s.diagnostics[""]`)
	}

	s.updateDiagnostics(ctx, nil, diagMap{"": {{Message: "bad"}}}, false)
	if err := s.updateOrphanedFileDiagnostics(ctx, 1, diagMap{"": {{Message: "orphan"}}}); err != nil {
		t.Fatalf("updateOrphanedFileDiagnostics failed: %v", err)
	}
	if hasEmptyDiag() {
		t.Fatal("empty URI unexpectedly stored in s.diagnostics")
	}

	s.diagnosticsMu.Lock()
	err := s.publishFileDiagnosticsLocked(ctx, make(viewSet), "", 0, &fileDiagnostics{mustPublish: true})
	s.diagnosticsMu.Unlock()
	if err == nil {
		t.Fatal(`publishFileDiagnosticsLocked("") = nil, want error`)
	}
	if len(client.published) != 0 {
		t.Fatalf("unexpected PublishDiagnostics calls: %+v", client.published)
	}
}
