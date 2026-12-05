// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fake

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/internal/testenv"
)

// TestSandboxIgnoresGoEnvModCache checks that the sandbox's go commands use
// the sandbox's own module cache, and that Sandbox.Close does not clean a
// module cache named in the user's go env file, as 'go env -w
// GOMODCACHE=...' sets it (golang/go#83622).
func TestSandboxIgnoresGoEnvModCache(t *testing.T) {
	testenv.NeedsTool(t, "go")

	dir := t.TempDir()
	modcache := filepath.Join(dir, "modcache")
	marker := filepath.Join(modcache, "example.com", "m@v1.0.0", "m.go")
	if err := os.MkdirAll(filepath.Dir(marker), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("package m\n"), 0644); err != nil {
		t.Fatal(err)
	}
	goenv := filepath.Join(dir, "goenv")
	if err := os.WriteFile(goenv, []byte("GOMODCACHE="+modcache+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOENV", goenv)

	sb, err := NewSandbox(nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := sb.RunGoCommand(t.Context(), "", "env", []string{"GOMODCACHE"}, nil, false)
	if err != nil {
		t.Error(err) // not Fatal: Close must still run
	} else if got, want := strings.TrimSpace(string(out)), sb.GOMODCACHE(); got != want {
		t.Errorf("go env GOMODCACHE = %q, want %q", got, want)
	}
	if err := sb.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("Sandbox.Close removed the module cache named in GOENV: %v", err)
	}
}
