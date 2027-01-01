// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package filewatcher_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/gopls/internal/filewatcher"
	"golang.org/x/tools/gopls/internal/protocol"
)

func TestScanner(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		name = filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(name), 0777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0666); err != nil {
			t.Fatal(err)
		}
	}
	var s filewatcher.Scanner
	check := func(recursive bool, want map[string]protocol.FileChangeType) {
		t.Helper()
		got := make(map[string]protocol.FileChangeType)
		for _, e := range s.Scan(map[string]bool{dir: recursive}) {
			rel, err := filepath.Rel(dir, e.URI.Path())
			if err != nil {
				t.Fatal(err)
			}
			got[filepath.ToSlash(rel)] = e.Type
		}
		if !maps.Equal(got, want) {
			t.Errorf("Scan(recursive=%t) = %v, want %v", recursive, got, want)
		}
	}

	write("a.go", "package a")
	write("b.go", "package a")
	write("sub/c.go", "package sub")
	check(false, map[string]protocol.FileChangeType{
		"a.go": protocol.Created,
		"b.go": protocol.Created,
	})
	check(false, nil) // no changes

	write("a.go", "package a // changed")
	write("go.mod", "module a")
	write("README.md", "ignored")
	write("sub/d.go", "package sub")
	if err := os.Remove(filepath.Join(dir, "b.go")); err != nil {
		t.Fatal(err)
	}
	check(false, map[string]protocol.FileChangeType{
		"a.go":   protocol.Changed,
		"go.mod": protocol.Created,
		"b.go":   protocol.Deleted,
	})

	// Files in subdirectories appear once the scan becomes recursive.
	write("testdata/x.go", "package ignored")
	write(".git/y.go", "package ignored")
	check(true, map[string]protocol.FileChangeType{
		"sub/c.go": protocol.Created,
		"sub/d.go": protocol.Created,
	})
	if err := os.RemoveAll(filepath.Join(dir, "sub")); err != nil {
		t.Fatal(err)
	}
	check(true, map[string]protocol.FileChangeType{
		"sub/c.go": protocol.Deleted,
		"sub/d.go": protocol.Deleted,
	})

	// Add records new files silently, but doesn't hide changes to known ones.
	write("a.go", "package a // changed again")
	write("sub/e.go", "package sub")
	s.Add(map[string]bool{filepath.Join(dir, "sub"): true, dir: false})
	write("sub/f.go", "package sub")
	check(true, map[string]protocol.FileChangeType{
		"a.go":     protocol.Changed,
		"sub/f.go": protocol.Created,
	})

	// Files that leave the scope of the scan are not reported as deleted.
	check(false, nil)
}

func TestScannerFile(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "go.work")
	var s filewatcher.Scanner
	check := func(want ...protocol.FileEvent) {
		t.Helper()
		if got := s.Scan(map[string]bool{work: false}); !slices.Equal(got, want) {
			t.Errorf("Scan = %v, want %v", got, want)
		}
	}
	check() // doesn't exist
	for _, name := range []string{work, filepath.Join(dir, "a.go")} {
		if err := os.WriteFile(name, nil, 0666); err != nil {
			t.Fatal(err)
		}
	}
	uri := protocol.URIFromPath(work)
	check(protocol.FileEvent{URI: uri, Type: protocol.Created})
	check()
	if err := os.Remove(work); err != nil {
		t.Fatal(err)
	}
	check(protocol.FileEvent{URI: uri, Type: protocol.Deleted})
}

func TestScannerSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("package a"), 0666); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "a.go")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	var s filewatcher.Scanner
	s.Add(map[string]bool{dir: true})
	if err := os.WriteFile(target, []byte("package a // changed"), 0666); err != nil {
		t.Fatal(err)
	}
	if got := s.Scan(map[string]bool{dir: true}); len(got) != 1 || got[0].Type != protocol.Changed {
		t.Errorf("Scan = %v, want one change", got)
	}
}
