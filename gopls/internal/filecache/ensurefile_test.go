// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package filecache

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sync/errgroup"
)

func TestEnsureFile(t *testing.T) {
	want := []byte("0123456789abcdef0123456789abcdef")

	t.Run("create", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "exe.sha256")
		if err := ensureFile(path, want); err != nil {
			t.Fatalf("ensureFile failed: %v", err)
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("ReadFile = (%x, %v), want (%x, nil)", got, err, want)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "exe.sha256" {
			t.Fatalf("unexpected directory entries after ensureFile: %v", entries)
		}
	})

	t.Run("idempotent", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "exe.sha256")
		if err := ensureFile(path, want); err != nil {
			t.Fatalf("initial ensureFile failed: %v", err)
		}
		if err := ensureFile(path, want); err != nil {
			t.Fatalf("repeated ensureFile failed: %v", err)
		}
	})

	t.Run("mismatch", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "exe.sha256")
		if err := ensureFile(path, want); err != nil {
			t.Fatalf("initial ensureFile failed: %v", err)
		}
		other := []byte("fedcba9876543210fedcba9876543210")
		if err := ensureFile(path, other); err == nil {
			t.Fatalf("ensureFile succeeded with mismatched content, want error")
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("mismatched ensureFile modified existing file: got (%x, %v), want (%x, nil)", got, err, want)
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "exe.sha256")

		start := make(chan struct{})
		var group errgroup.Group
		for range 16 {
			group.Go(func() error {
				<-start
				return ensureFile(path, want)
			})
		}
		close(start)
		if err := group.Wait(); err != nil {
			t.Fatalf("concurrent ensureFile failed: %v", err)
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("ReadFile = (%x, %v), want (%x, nil)", got, err, want)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "exe.sha256" {
			t.Fatalf("unexpected directory entries after concurrent ensureFile: %v", entries)
		}
	})
}
