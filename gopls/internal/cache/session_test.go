// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/tools/gopls/internal/file"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/settings"
	"golang.org/x/tools/gopls/internal/test/integration/fake"
	"golang.org/x/tools/internal/event"
	"golang.org/x/tools/internal/event/core"
	"golang.org/x/tools/internal/event/keys"
	"golang.org/x/tools/internal/event/label"
	"golang.org/x/tools/internal/testenv"
)

func TestZeroConfigAlgorithm(t *testing.T) {
	testenv.NeedsExec(t) // executes the Go command
	t.Setenv("GOPACKAGESDRIVER", "off")

	type viewSummary struct {
		// fields exported for cmp.Diff
		Type ViewType
		Root string
		Env  []string
	}

	type folderSummary struct {
		dir     string
		options func(dir string) map[string]any // options may refer to the temp dir
	}

	includeReplaceInWorkspace := func(string) map[string]any {
		return map[string]any{
			"includeReplaceInWorkspace": true,
		}
	}

	type test struct {
		name    string
		files   map[string]string // use a map rather than txtar as file content is tiny
		folders []folderSummary
		open    []string // open files
		want    []viewSummary
	}

	tests := []test{
		// TODO(rfindley): add a test for GOPACKAGESDRIVER.
		// Doing so doesn't yet work using options alone (user env is not honored)

		// TODO(rfindley): add a test for degenerate cases, such as missing
		// workspace folders (once we decide on the correct behavior).
		{
			"basic go.work workspace",
			map[string]string{
				"go.work":  "go 1.18\nuse (\n\t./a\n\t./b\n)\n",
				"a/go.mod": "module golang.org/a\ngo 1.18\n",
				"b/go.mod": "module golang.org/b\ngo 1.18\n",
			},
			[]folderSummary{{dir: "."}},
			nil,
			[]viewSummary{{GoWorkView, ".", nil}},
		},
		{
			"basic go.mod workspace",
			map[string]string{
				"go.mod": "module golang.org/a\ngo 1.18\n",
			},
			[]folderSummary{{dir: "."}},
			nil,
			[]viewSummary{{GoModView, ".", nil}},
		},
		{
			"basic GOPATH workspace",
			map[string]string{
				"src/golang.org/a/a.go": "package a",
				"src/golang.org/b/b.go": "package b",
			},
			[]folderSummary{{
				dir: "src",
				options: func(dir string) map[string]any {
					return map[string]any{
						"env": map[string]any{
							"GO111MODULE": "", // golang/go#70196: must be unset
							"GOPATH":      dir,
						},
					}
				},
			}},
			[]string{"src/golang.org/a//a.go", "src/golang.org/b/b.go"},
			[]viewSummary{{GOPATHView, "src", nil}},
		},
		{
			"basic AdHoc workspace",
			map[string]string{
				"foo.go": "package foo",
			},
			[]folderSummary{{dir: "."}},
			nil,
			[]viewSummary{{AdHocView, ".", nil}},
		},
		{
			"multi-folder workspace",
			map[string]string{
				"a/go.mod": "module golang.org/a\ngo 1.18\n",
				"b/go.mod": "module golang.org/b\ngo 1.18\n",
			},
			[]folderSummary{{dir: "a"}, {dir: "b"}},
			nil,
			[]viewSummary{{GoModView, "a", nil}, {GoModView, "b", nil}},
		},
		{
			"multi-module workspace",
			map[string]string{
				"a/go.mod": "module golang.org/a\ngo 1.18\n",
				"b/go.mod": "module golang.org/b\ngo 1.18\n",
			},
			[]folderSummary{{dir: "."}},
			nil,
			[]viewSummary{{AdHocView, ".", nil}},
		},
		{
			"zero-config open module",
			map[string]string{
				"a/go.mod": "module golang.org/a\ngo 1.18\n",
				"a/a.go":   "package a",
				"b/go.mod": "module golang.org/b\ngo 1.18\n",
				"b/b.go":   "package b",
			},
			[]folderSummary{{dir: "."}},
			[]string{"a/a.go"},
			[]viewSummary{
				{AdHocView, ".", nil},
				{GoModView, "a", nil},
			},
		},
		{
			"zero-config open modules",
			map[string]string{
				"a/go.mod": "module golang.org/a\ngo 1.18\n",
				"a/a.go":   "package a",
				"b/go.mod": "module golang.org/b\ngo 1.18\n",
				"b/b.go":   "package b",
			},
			[]folderSummary{{dir: "."}},
			[]string{"a/a.go", "b/b.go"},
			[]viewSummary{
				{AdHocView, ".", nil},
				{GoModView, "a", nil},
				{GoModView, "b", nil},
			},
		},
		{
			"unified workspace",
			map[string]string{
				"go.work":  "go 1.18\nuse (\n\t./a\n\t./b\n)\n",
				"a/go.mod": "module golang.org/a\ngo 1.18\n",
				"a/a.go":   "package a",
				"b/go.mod": "module golang.org/b\ngo 1.18\n",
				"b/b.go":   "package b",
			},
			[]folderSummary{{dir: "."}},
			[]string{"a/a.go", "b/b.go"},
			[]viewSummary{{GoWorkView, ".", nil}},
		},
		{
			"go.work from env",
			map[string]string{
				"nested/go.work": "go 1.18\nuse (\n\t../a\n\t../b\n)\n",
				"a/go.mod":       "module golang.org/a\ngo 1.18\n",
				"a/a.go":         "package a",
				"b/go.mod":       "module golang.org/b\ngo 1.18\n",
				"b/b.go":         "package b",
			},
			[]folderSummary{{
				dir: ".",
				options: func(dir string) map[string]any {
					return map[string]any{
						"env": map[string]any{
							"GOWORK": filepath.Join(dir, "nested", "go.work"),
						},
					}
				},
			}},
			[]string{"a/a.go", "b/b.go"},
			[]viewSummary{{GoWorkView, ".", nil}},
		},
		{
			"independent module view",
			map[string]string{
				"go.work":  "go 1.18\nuse (\n\t./a\n)\n", // not using b
				"a/go.mod": "module golang.org/a\ngo 1.18\n",
				"a/a.go":   "package a",
				"b/go.mod": "module golang.org/a\ngo 1.18\n",
				"b/b.go":   "package b",
			},
			[]folderSummary{{dir: "."}},
			[]string{"a/a.go", "b/b.go"},
			[]viewSummary{
				{GoWorkView, ".", nil},
				{GoModView, "b", []string{"GOWORK=off"}},
			},
		},
		{
			"multiple go.work",
			map[string]string{
				"go.work":    "go 1.18\nuse (\n\t./a\n\t./b\n)\n",
				"a/go.mod":   "module golang.org/a\ngo 1.18\n",
				"a/a.go":     "package a",
				"b/go.work":  "go 1.18\nuse (\n\t.\n\t./c\n)\n",
				"b/go.mod":   "module golang.org/b\ngo 1.18\n",
				"b/b.go":     "package b",
				"b/c/go.mod": "module golang.org/c\ngo 1.18\n",
			},
			[]folderSummary{{dir: "."}},
			[]string{"a/a.go", "b/b.go", "b/c/c.go"},
			[]viewSummary{{GoWorkView, ".", nil}, {GoWorkView, "b", nil}},
		},
		{
			"multiple go.work, c unused",
			map[string]string{
				"go.work":    "go 1.18\nuse (\n\t./a\n\t./b\n)\n",
				"a/go.mod":   "module golang.org/a\ngo 1.18\n",
				"a/a.go":     "package a",
				"b/go.work":  "go 1.18\nuse (\n\t.\n)\n",
				"b/go.mod":   "module golang.org/b\ngo 1.18\n",
				"b/b.go":     "package b",
				"b/c/go.mod": "module golang.org/c\ngo 1.18\n",
			},
			[]folderSummary{{dir: "."}},
			[]string{"a/a.go", "b/b.go", "b/c/c.go"},
			[]viewSummary{{GoWorkView, ".", nil}, {GoModView, "b/c", []string{"GOWORK=off"}}},
		},
		{
			"go.mod with nested replace",
			map[string]string{
				"go.mod":   "module golang.org/a\n require golang.org/b v1.2.3\nreplace example.com/b => ./b",
				"a.go":     "package a",
				"b/go.mod": "module golang.org/b\ngo 1.18\n",
				"b/b.go":   "package b",
			},
			[]folderSummary{{dir: ".", options: includeReplaceInWorkspace}},
			[]string{"a/a.go", "b/b.go"},
			[]viewSummary{{GoModView, ".", nil}},
		},
		{
			"go.mod with parent replace, parent folder",
			map[string]string{
				"go.mod":   "module golang.org/a",
				"a.go":     "package a",
				"b/go.mod": "module golang.org/b\ngo 1.18\nrequire golang.org/a v1.2.3\nreplace golang.org/a => ../",
				"b/b.go":   "package b",
			},
			[]folderSummary{{dir: ".", options: includeReplaceInWorkspace}},
			[]string{"a/a.go", "b/b.go"},
			[]viewSummary{{GoModView, ".", nil}, {GoModView, "b", nil}},
		},
		{
			"go.mod with multiple replace",
			map[string]string{
				"go.mod": `
module golang.org/root

require (
	golang.org/a v1.2.3
	golang.org/b v1.2.3
	golang.org/c v1.2.3
)

replace (
	golang.org/b => ./b
	golang.org/c => ./c
	// Note: d is not replaced
)
`,
				"a.go":     "package a",
				"b/go.mod": "module golang.org/b\ngo 1.18",
				"b/b.go":   "package b",
				"c/go.mod": "module golang.org/c\ngo 1.18",
				"c/c.go":   "package c",
				"d/go.mod": "module golang.org/d\ngo 1.18",
				"d/d.go":   "package d",
			},
			[]folderSummary{{dir: ".", options: includeReplaceInWorkspace}},
			[]string{"b/b.go", "c/c.go", "d/d.go"},
			[]viewSummary{{GoModView, ".", nil}, {GoModView, "d", nil}},
		},
		{
			"go.mod with replace outside the workspace",
			map[string]string{
				"go.mod":   "module golang.org/a\ngo 1.18",
				"a.go":     "package a",
				"b/go.mod": "module golang.org/b\ngo 1.18\nrequire golang.org/a v1.2.3\nreplace golang.org/a => ../",
				"b/b.go":   "package b",
			},
			[]folderSummary{{dir: "b"}},
			[]string{"a.go", "b/b.go"},
			[]viewSummary{{GoModView, "b", nil}},
		},
		{
			"go.mod with replace directive; workspace replace off",
			map[string]string{
				"go.mod":   "module golang.org/a\n require golang.org/b v1.2.3\nreplace example.com/b => ./b",
				"a.go":     "package a",
				"b/go.mod": "module golang.org/b\ngo 1.18\n",
				"b/b.go":   "package b",
			},
			[]folderSummary{{
				dir: ".",
				options: func(string) map[string]any {
					return map[string]any{
						"includeReplaceInWorkspace": false,
					}
				},
			}},
			[]string{"a/a.go", "b/b.go"},
			[]viewSummary{{GoModView, ".", nil}, {GoModView, "b", nil}},
		},
	}

	for _, test := range tests {
		ctx := context.Background()
		t.Run(test.name, func(t *testing.T) {
			dir := writeFiles(t, test.files)
			rel := fake.RelativeTo(dir)
			fs := newMemoizedFS()

			toURI := func(path string) protocol.DocumentURI {
				return protocol.URIFromPath(rel.AbsPath(path))
			}

			var folders []*Folder
			for _, f := range test.folders {
				opts := settings.DefaultOptions()
				if f.options != nil {
					_, errs := opts.Set(f.options(dir))
					for _, err := range errs {
						t.Fatal(err)
					}
				}
				uri := toURI(f.dir)
				env, err := FetchGoEnv(ctx, uri, opts)
				if err != nil {
					t.Fatalf("FetchGoEnv failed: %v", err)
				}
				t.Logf("FetchGoEnv(%q) = %+v", uri, env)
				folders = append(folders, &Folder{
					Dir:     uri,
					Name:    path.Base(f.dir),
					Options: opts,
					Env:     *env,
				})
			}

			var openFiles []protocol.DocumentURI
			for _, path := range test.open {
				openFiles = append(openFiles, toURI(path))
			}

			defs, err := selectViewDefs(ctx, fs, folders, openFiles)
			if err != nil {
				t.Fatal(err)
			}
			var got []viewSummary
			for _, def := range defs {
				got = append(got, viewSummary{
					Type: def.Type(),
					Root: rel.RelPath(def.root.Path()),
					Env:  def.EnvOverlay(),
				})
			}
			if diff := cmp.Diff(test.want, got); diff != "" {
				t.Errorf("selectViews() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// TODO(rfindley): this function could be meaningfully factored with the
// various other test helpers of this nature.
func writeFiles(t *testing.T, files map[string]string) string {
	root := t.TempDir()

	// This unfortunate step is required because gopls output
	// expands symbolic links in its input file names (arguably it
	// should not), and on macOS the temp dir is in /var -> private/var.
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}

	for name, content := range files {
		filename := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(filename), 0777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(content), 0666); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestOrphanedFileDiagnostics_Shutdown verifies that session operations,
// particularly OrphanedFileDiagnostics and SnapshotOf, fail cleanly with
// ErrSessionShutdown when the session shuts down, including when views and
// overlays are present. This prevents race conditions where in-flight
// background diagnostics emit false-positive warnings during shutdown.
func TestOrphanedFileDiagnostics_Shutdown(t *testing.T) {
	testenv.NeedsExec(t)
	t.Setenv("GOPACKAGESDRIVER", "off")

	// The module is in "a". b/b.go is not in the module, so it is orphaned.
	files := map[string]string{
		"a/go.mod": "module example.com/a\ngo 1.18\n",
		"a/a.go":   "package a\n",
		"b/b.go":   "package b\n",
	}
	dir := writeFiles(t, files)
	toURI := func(name string) protocol.DocumentURI {
		return protocol.URIFromPath(filepath.Join(dir, name))
	}

	ctx := t.Context()
	session := NewSession(ctx, New(nil))

	opts := settings.DefaultOptions()
	env, err := FetchGoEnv(ctx, toURI("a"), opts)
	if err != nil {
		t.Fatal(err)
	}
	folder := &Folder{Dir: toURI("a"), Name: "a", Options: opts, Env: *env}
	_, _, release, err := session.NewView(ctx, folder)
	if err != nil {
		t.Fatal(err)
	}
	release()

	// Open a file in the module and the orphaned file. For the orphaned file,
	// no view has a real package, so SnapshotOf uses its fallback path.
	var mods []file.Modification
	for _, name := range []string{"a/a.go", "b/b.go"} {
		mods = append(mods, file.Modification{
			URI:        toURI(name),
			Action:     file.Open,
			Version:    1,
			Text:       []byte(files[name]),
			LanguageID: "go",
		})
	}
	if _, err := session.DidModifyFiles(ctx, mods); err != nil {
		t.Fatal(err)
	}

	// Make sure that b/b.go is orphaned before shutdown.
	bURI := toURI("b/b.go")
	diags, err := session.OrphanedFileDiagnostics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(diags[bURI]) == 0 {
		t.Fatalf("OrphanedFileDiagnostics before Shutdown: no diagnostics for %s, want at least one", bURI)
	}

	snapshotOf := func(uri protocol.DocumentURI) error {
		_, release, err := session.SnapshotOf(ctx, uri)
		if err == nil {
			release()
		}
		return err
	}

	// Call OrphanedFileDiagnostics and SnapshotOf repeatedly while
	// Shutdown runs, as background diagnostics do when the client exits.
	// Each call must succeed or return ErrSessionShutdown.
	//
	// This is a smoke test for data races (run with -race). It does not
	// reliably hit the narrow race where SnapshotOf gets a list of views that
	// is not empty, and then each view shuts down before it gives a snapshot.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := session.OrphanedFileDiagnostics(ctx); err != nil && !errors.Is(err, ErrSessionShutdown) {
				t.Errorf("concurrent OrphanedFileDiagnostics returned %v, want nil or %v", err, ErrSessionShutdown)
			}
			if err := snapshotOf(bURI); err != nil && !errors.Is(err, ErrSessionShutdown) {
				t.Errorf("concurrent SnapshotOf returned %v, want nil or %v", err, ErrSessionShutdown)
			}
		}
	})

	session.Shutdown(ctx)
	close(stop)
	wg.Wait()

	// After Shutdown, all session operations must return ErrSessionShutdown.
	for _, check := range []struct {
		name string
		f    func() error
	}{
		{"OrphanedFileDiagnostics", func() error { _, err := session.OrphanedFileDiagnostics(ctx); return err }},
		{"SnapshotOf", func() error { return snapshotOf(bURI) }},
		{"NewView", func() error { _, _, _, err := session.NewView(ctx, folder); return err }},
		{"ResetView", func() error { _, err := session.ResetView(ctx, toURI("a")); return err }},
		{"DidModifyFiles", func() error { _, err := session.DidModifyFiles(ctx, nil); return err }},
	} {
		if err := check.f(); !errors.Is(err, ErrSessionShutdown) {
			t.Errorf("%s after Shutdown returned %v, want %v", check.name, err, ErrSessionShutdown)
		}
	}
}

// TestMetadataForFileTestVariants checks that MetadataForFile restores
// the test variants of a package after a load of an importer has
// restored only the ordinary package (golang/go#83277), and that it does
// not keep reloading for a test variant that no longer exists.
func TestMetadataForFileTestVariants(t *testing.T) {
	testenv.NeedsExec(t)
	t.Setenv("GOPACKAGESDRIVER", "off")

	const (
		hubPkg = "example.com/a/hub"
		hubTV  = "example.com/a/hub [example.com/a/hub.test]"
		usePkg = "example.com/a/use"
		useITV = "example.com/a/use [example.com/a/hub.test]"
	)
	files := map[string]string{
		"go.mod":            "module example.com/a\ngo 1.18\n",
		"hub/hub.go":        "package hub\n\nfunc Pulse() int { return 1 }\n",
		"hub/hub.s":         "",
		"hub/hub_test.go":   "package hub\n\nvar _ = Pulse()\n",
		"hub/hub_x_test.go": "package hub_test\n\nimport _ \"example.com/a/use\"\n",
		"use/use.go":        "package use\n\nimport \"example.com/a/hub\"\n\nvar _ = hub.Pulse()\n",
	}

	// setupWith loads a workspace of the given files with the given options,
	// applies the modification returned by mod, and returns the resulting
	// snapshot and a function that maps a file name to its URI.
	setupWith := func(t *testing.T, files map[string]string, options map[string]any, mod func(toURI func(string) protocol.DocumentURI) file.Modification) (*Snapshot, func(string) protocol.DocumentURI) {
		dir := writeFiles(t, files)
		toURI := func(name string) protocol.DocumentURI {
			return protocol.URIFromPath(filepath.Join(dir, name))
		}
		ctx := t.Context()
		session := NewSession(ctx, New(nil))
		t.Cleanup(func() { session.Shutdown(context.Background()) })

		opts := settings.DefaultOptions()
		if _, errs := opts.Set(options); len(errs) > 0 {
			t.Fatal(errs)
		}
		env, err := FetchGoEnv(ctx, toURI(""), opts)
		if err != nil {
			t.Fatal(err)
		}
		folder := &Folder{Dir: toURI(""), Name: "a", Options: opts, Env: *env}
		view, snapshot, release, err := session.NewView(ctx, folder)
		if err != nil {
			t.Fatal(err)
		}
		err = snapshot.awaitLoaded(ctx)
		release()
		if err != nil {
			t.Fatal(err)
		}

		if _, err := session.DidModifyFiles(ctx, []file.Modification{mod(toURI)}); err != nil {
			t.Fatal(err)
		}
		snapshot, release, err = view.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		return snapshot, toURI
	}
	setup := func(t *testing.T, mod func(toURI func(string) protocol.DocumentURI) file.Modification) (*Snapshot, func(string) protocol.DocumentURI) {
		return setupWith(t, files, nil, mod)
	}

	// metadataIDs calls MetadataForFile and returns the sorted package IDs
	// and the number of loads it ran.
	metadataIDs := func(t *testing.T, s *Snapshot, uri protocol.DocumentURI, removeITVs bool) ([]PackageID, uint64) {
		before := atomic.LoadUint64(&loadID)
		mps, err := s.MetadataForFile(t.Context(), uri, removeITVs)
		if err != nil {
			t.Fatal(err)
		}
		var got []PackageID
		for _, mp := range mps {
			got = append(got, mp.ID)
		}
		slices.Sort(got)
		return got, atomic.LoadUint64(&loadID) - before
	}

	check := func(t *testing.T, s *Snapshot, uri protocol.DocumentURI, removeITVs bool, want []PackageID) {
		t.Helper()
		got, _ := metadataIDs(t, s, uri, removeITVs)
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("MetadataForFile(%s, %t) mismatch (-want +got):\n%s", path.Base(uri.Path()), removeITVs, diff)
		}
	}

	checkNoLoad := func(t *testing.T, s *Snapshot, uri protocol.DocumentURI, removeITVs bool) {
		t.Helper()
		if _, loads := metadataIDs(t, s, uri, removeITVs); loads != 0 {
			t.Errorf("MetadataForFile(%s, %t) ran %d loads, want 0", path.Base(uri.Path()), removeITVs, loads)
		}
	}

	marked := func(s *Snapshot, id PackageID) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		_, ok := s.shouldLoad.Get(id)
		return ok
	}

	// Changing the imports of hub.go invalidates hub, its test variants and
	// its importers, including the intermediate test variant of use.
	changeHub := func(toURI func(string) protocol.DocumentURI) file.Modification {
		return file.Modification{
			URI:        toURI("hub/hub.go"),
			Action:     file.Open,
			Version:    1,
			Text:       []byte("package hub\n\nimport _ \"fmt\"\n\nfunc Pulse() int { return 1 }\n"),
			LanguageID: "go",
		}
	}

	t.Run("in-package test variant", func(t *testing.T) {
		s, toURI := setup(t, changeHub)

		// Hover and completion load use.go this way, which restores
		// package hub only as a dependency.
		metadataIDs(t, s, toURI("use/use.go"), true)
		if !marked(s, hubTV) {
			t.Fatalf("after loading use.go, %q is not marked for reloading; the test does not reach the bug", hubTV)
		}
		check(t, s, toURI("hub/hub.go"), true, []PackageID{hubPkg, hubTV})
	})

	t.Run("in-package test variant from test file", func(t *testing.T) {
		s, toURI := setup(t, changeHub)

		// A load of hub_test.go restores the test variant only. The mark of
		// the ordinary package must survive it, so that the workspace
		// reload restores the package.
		check(t, s, toURI("hub/hub_test.go"), true, []PackageID{hubTV})
		if !marked(s, hubPkg) {
			t.Fatalf("after loading hub_test.go, %q is no longer marked for reloading", hubPkg)
		}
		if err := s.awaitLoaded(t.Context()); err != nil {
			t.Fatal(err)
		}
		check(t, s, toURI("hub/hub.go"), true, []PackageID{hubPkg, hubTV})
	})

	t.Run("assembly file", func(t *testing.T) {
		s, toURI := setup(t, changeHub)

		metadataIDs(t, s, toURI("use/use.go"), true)
		// A load of hub.s restores no package, so it must neither run nor
		// clear the mark of the test variant.
		checkNoLoad(t, s, toURI("hub/hub.s"), true)
		if !marked(s, hubTV) {
			t.Fatalf("after loading hub.s, %q is no longer marked for reloading", hubTV)
		}
		check(t, s, toURI("hub/hub.go"), true, []PackageID{hubPkg, hubTV})
	})

	t.Run("standalone file", func(t *testing.T) {
		// With the "tool" tag in both standaloneTags and buildFlags,
		// main.go is a file of package tool, but a load of main.go loads it
		// alone, as a standalone file. It must not run, nor clear the mark
		// of the in-package test variant, which it would not restore.
		const toolTV = "example.com/a/tool [example.com/a/tool.test]"
		files := map[string]string{
			"go.mod":            "module example.com/a\ngo 1.18\n",
			"tool/main.go":      "//go:build tool\n\npackage main\n\nfunc main() {}\n",
			"tool/main_test.go": "package main\n",
		}
		options := map[string]any{
			"standaloneTags": []any{"tool"},
			"buildFlags":     []any{"-tags=tool"},
		}
		s, toURI := setupWith(t, files, options, func(toURI func(string) protocol.DocumentURI) file.Modification {
			return file.Modification{
				URI:        toURI("tool/main_test.go"),
				Action:     file.Open,
				Version:    1,
				Text:       []byte("package main\n\nimport _ \"fmt\"\n"),
				LanguageID: "go",
			}
		})

		if !marked(s, toolTV) {
			t.Fatalf("after changing main_test.go, %q is not marked for reloading; the test does not reach the bug", toolTV)
		}
		checkNoLoad(t, s, toURI("tool/main.go"), true)
		if !marked(s, toolTV) {
			t.Errorf("after MetadataForFile(main.go), %q is no longer marked for reloading", toolTV)
		}
	})

	t.Run("intermediate test variant", func(t *testing.T) {
		s, toURI := setup(t, changeHub)
		use := toURI("use/use.go")

		metadataIDs(t, s, use, true)
		if !marked(s, useITV) {
			t.Fatalf("after loading use.go, %q is not marked for reloading; the test does not reach the bug", useITV)
		}
		// Without intermediate test variants, there is nothing to reload.
		checkNoLoad(t, s, use, true)
		check(t, s, use, false, []PackageID{usePkg, useITV})
		checkNoLoad(t, s, use, false)
	})

	t.Run("intermediate test variant on first load", func(t *testing.T) {
		s, toURI := setup(t, changeHub)

		// The file load restores package use, whose intermediate test
		// variant is still marked.
		check(t, s, toURI("use/use.go"), false, []PackageID{usePkg, useITV})
	})

	t.Run("deleted test file", func(t *testing.T) {
		// Deleting the only in-package test file invalidates a test variant
		// that no load can restore.
		s, toURI := setup(t, func(toURI func(string) protocol.DocumentURI) file.Modification {
			uri := toURI("hub/hub_test.go")
			if err := os.Remove(uri.Path()); err != nil {
				t.Fatal(err)
			}
			return file.Modification{URI: uri, Action: file.Delete, OnDisk: true, Version: -1}
		})
		hub := toURI("hub/hub.go")

		if !marked(s, hubTV) {
			t.Fatalf("after deleting hub_test.go, %q is not marked for reloading; the test does not reach the bug", hubTV)
		}
		check(t, s, hub, true, []PackageID{hubPkg})
		if marked(s, hubTV) {
			t.Errorf("after loading hub.go, %q is still marked for reloading", hubTV)
		}
		checkNoLoad(t, s, hub, true)
	})
}

// TestReloadWorkspaceSerialization checks that concurrent calls to
// awaitLoaded on a snapshot with invalidated packages serialize via
// View.reloadSema and execute only a single package load (golang/go#81408).
func TestReloadWorkspaceSerialization(t *testing.T) {
	testenv.NeedsExec(t)
	t.Setenv("GOPACKAGESDRIVER", "off")

	files := map[string]string{
		"go.mod": "module example.com/a\ngo 1.18\n",
		"a.go":   "package a\n",
	}
	dir := writeFiles(t, files)
	toURI := func(name string) protocol.DocumentURI {
		return protocol.URIFromPath(filepath.Join(dir, name))
	}

	ctx := t.Context()
	session := NewSession(ctx, New(nil))
	defer session.Shutdown(ctx)

	opts := settings.DefaultOptions()
	env, err := FetchGoEnv(ctx, toURI(""), opts)
	if err != nil {
		t.Fatal(err)
	}
	folder := &Folder{Dir: toURI(""), Name: "a", Options: opts, Env: *env}
	view, snapshot, release, err := session.NewView(ctx, folder)
	if err != nil {
		t.Fatal(err)
	}
	if err := snapshot.awaitLoaded(ctx); err != nil {
		release()
		t.Fatal(err)
	}
	release()

	// Modify a.go's imports so that its package metadata is invalidated and
	// queued in snapshot.shouldLoad.
	if _, err := session.DidModifyFiles(ctx, []file.Modification{{
		URI:        toURI("a.go"),
		Action:     file.Open,
		Version:    1,
		Text:       []byte("package a\nimport _ \"fmt\"\n"),
		LanguageID: "go",
	}}); err != nil {
		t.Fatal(err)
	}

	snapshot, release, err = view.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	before := atomic.LoadUint64(&loadID)

	const goroutines = 10
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range goroutines {
		wg.Go(func() {
			<-start
			if err := snapshot.awaitLoaded(ctx); err != nil {
				t.Errorf("awaitLoaded failed: %v", err)
			}
		})
	}
	close(start)
	wg.Wait()

	if loads := atomic.LoadUint64(&loadID) - before; loads != 1 {
		t.Errorf("concurrent awaitLoaded executed %d package loads, want 1", loads)
	}
}

// TestReloadWorkspaceNewPackageDirs checks which directories changes on
// disk record in Snapshot.newPackageDirs, that a workspace reload loads
// them even in a module with no package yet, and that it forgets them
// unless it is cancelled (golang/go#83278).
func TestReloadWorkspaceNewPackageDirs(t *testing.T) {
	testenv.NeedsExec(t)
	t.Setenv("GOPACKAGESDRIVER", "off")

	// The module has no package yet.
	dir := writeFiles(t, map[string]string{"go.mod": "module example.com/a\ngo 1.21\n"})
	toURI := func(name string) protocol.DocumentURI {
		return protocol.URIFromPath(filepath.Join(dir, name))
	}

	ctx := t.Context()
	session := NewSession(ctx, New(nil))
	defer session.Shutdown(ctx)

	opts := settings.DefaultOptions()
	env, err := FetchGoEnv(ctx, toURI(""), opts)
	if err != nil {
		t.Fatal(err)
	}
	view, snapshot, release, err := session.NewView(ctx, &Folder{Dir: toURI(""), Name: "a", Options: opts, Env: *env})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { release() }()

	// change writes the files, reports them to the session as changed on
	// disk, and sets snapshot to the result.
	change := func(files map[string]string) {
		t.Helper()
		var mods []file.Modification
		for name, content := range files {
			if err := os.MkdirAll(filepath.Dir(toURI(name).Path()), 0777); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(toURI(name).Path(), []byte(content), 0666); err != nil {
				t.Fatal(err)
			}
			mods = append(mods, file.Modification{URI: toURI(name), Action: file.Change, OnDisk: true})
		}
		if _, err := session.DidModifyFiles(ctx, mods); err != nil {
			t.Fatal(err)
		}
		release()
		if snapshot, release, err = view.Snapshot(); err != nil {
			t.Fatal(err)
		}
	}
	// recorded reports an error unless snapshot records exactly the
	// directories want, relative to the module root.
	recorded := func(want ...string) {
		t.Helper()
		snapshot.mu.Lock()
		defer snapshot.mu.Unlock()
		var got []string
		for d := range snapshot.newPackageDirs.All() {
			got = append(got, filepath.ToSlash(strings.TrimPrefix(d, dir)))
		}
		if !slices.Equal(got, want) {
			t.Errorf("recorded directories are %q, want %q", got, want)
		}
	}
	await := func() {
		t.Helper()
		if err := snapshot.awaitLoaded(ctx); err != nil {
			t.Fatal(err)
		}
	}
	await()

	// In a module with no package yet, the reload loads the first package
	// created on disk, with its test variant.
	change(map[string]string{"p/p.go": "package p\n", "p/p_test.go": "package p\n"})
	await()
	for _, id := range []PackageID{"example.com/a/p", "example.com/a/p [example.com/a/p.test]"} {
		if snapshot.Metadata(id) == nil {
			t.Errorf("after the reload, %q is unknown", id)
		}
	}

	// The load of a directory forgets it as it publishes the metadata, so
	// that a snapshot cloned before reloadWorkspace returns does not load it
	// again. The reload forgets the rest.
	change(map[string]string{"o/o.go": "package o\n", "v/v.go": "package v\n"})
	recorded("/o", "/v")
	if err := snapshot.load(ctx, NoNetwork, dirLoadScope(toURI("o").Path())); err != nil {
		t.Fatal(err)
	}
	recorded("/v")
	await()
	recorded()

	// A change to a file excluded from the build is recorded only if it
	// may have made the file part of the build.
	const excluded = "//go:build ignore\n\npackage x\n"
	change(map[string]string{"x/x.go": excluded})
	recorded("/x")
	await()
	change(map[string]string{"x/x.go": excluded + "\nfunc _() {}\n"})
	recorded()
	change(map[string]string{"x/x.go": "package x\n"})
	recorded("/x")
	await()

	// A directory that is not part of the workspace is forgotten too.
	change(map[string]string{"testdata/t.go": "package t\n"})
	recorded("/testdata")
	await()
	recorded()

	// The directories that two changes recorded are kept by a reload that
	// is cancelled during its load.
	change(map[string]string{"q/q.go": "package q\n"})
	change(map[string]string{"r/r.go": "package r\n"})
	recorded("/q", "/r")
	cancelled, cancel := context.WithCancel(ctx)
	// The exporter is global to the process: no test of this package may
	// run in parallel with this one.
	event.SetExporter(func(ctx context.Context, _ core.Event, lm label.Map) context.Context {
		if keys.Start.Get(lm) == "cache.snapshot.load" {
			cancel()
		}
		return ctx
	})
	t.Cleanup(func() { event.SetExporter(nil) })
	snapshot.reloadWorkspace(cancelled)
	if cancelled.Err() == nil {
		t.Fatal("the reload made no load")
	}
	recorded("/q", "/r")
}

// TestNewPackageDirTestVariants checks that the in-package test variant of
// a new package is loaded although a load of an importer has already made
// the package known, as a dependency: the workspace reload still loads the
// recorded directory, and MetadataForFile loads that directory alone
// (golang/go#83278).
func TestNewPackageDirTestVariants(t *testing.T) {
	testenv.NeedsExec(t)
	t.Setenv("GOPACKAGESDRIVER", "off")

	const (
		newPkg   = "example.com/a/n"
		newTV    = "example.com/a/n [example.com/a/n.test]"
		newXTest = "example.com/a/n_test [example.com/a/n.test]"
		otherPkg = "example.com/a/o"
	)

	// setup loads a workspace in which package use imports the missing
	// package n, creates n (with an external test) and testdata/t.go and
	// changes the unrelated package o on disk, and loads use.go, as hover
	// and completion do. It returns the resulting snapshot, a function
	// that returns the URI of a file of the workspace, and a function that
	// writes files (or deletes those with empty content), reports them as
	// changed on disk and returns the next snapshot.
	setup := func(t *testing.T) (*Snapshot, func(string) protocol.DocumentURI, func(map[string]string) *Snapshot) {
		dir := writeFiles(t, map[string]string{
			"go.mod":     "module example.com/a\ngo 1.21\n",
			"use/use.go": "package use\n\nimport _ \"example.com/a/n\"\n",
			"o/o.go":     "package o\n",
		})
		toURI := func(name string) protocol.DocumentURI {
			return protocol.URIFromPath(filepath.Join(dir, name))
		}
		ctx := t.Context()
		session := NewSession(ctx, New(nil))
		t.Cleanup(func() { session.Shutdown(context.Background()) })

		opts := settings.DefaultOptions()
		env, err := FetchGoEnv(ctx, toURI(""), opts)
		if err != nil {
			t.Fatal(err)
		}
		view, snapshot, release, err := session.NewView(ctx, &Folder{Dir: toURI(""), Name: "a", Options: opts, Env: *env})
		if err != nil {
			t.Fatal(err)
		}
		err = snapshot.awaitLoaded(ctx)
		release()
		if err != nil {
			t.Fatal(err)
		}

		change := func(files map[string]string) *Snapshot {
			t.Helper()
			var mods []file.Modification
			for name, content := range files {
				if content == "" {
					if err := os.Remove(toURI(name).Path()); err != nil {
						t.Fatal(err)
					}
					mods = append(mods, file.Modification{URI: toURI(name), Action: file.Delete, OnDisk: true, Version: -1})
					continue
				}
				if err := os.MkdirAll(filepath.Dir(toURI(name).Path()), 0777); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(toURI(name).Path(), []byte(content), 0666); err != nil {
					t.Fatal(err)
				}
				mods = append(mods, file.Modification{URI: toURI(name), Action: file.Change, OnDisk: true})
			}
			if _, err := session.DidModifyFiles(ctx, mods); err != nil {
				t.Fatal(err)
			}
			snapshot, release, err := view.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(release)
			return snapshot
		}
		snapshot = change(map[string]string{
			"n/n.go":        "package n\n\nfunc N() int { return 1 }\n",
			"n/n_test.go":   "package n\n\nvar _ = N()\n",
			"n/x_test.go":   "package n_test\n",
			"o/o.go":        "package o\n\nimport _ \"fmt\"\n",
			"testdata/t.go": "package t\n",
		})

		if err := snapshot.load(ctx, NoNetwork, fileLoadScope(toURI("use/use.go"))); err != nil {
			t.Fatal(err)
		}
		snapshot.mu.Lock()
		recorded := snapshot.newPackageDirs.Contains(toURI("n").Path())
		snapshot.mu.Unlock()
		if !recorded || snapshot.Metadata(newPkg) == nil || snapshot.Metadata(newTV) != nil {
			t.Fatalf("after loading use.go: directory n recorded = %t, %q known = %t, %q known = %t, want true, true, false; the test does not reach the case",
				recorded, newPkg, snapshot.Metadata(newPkg) != nil, newTV, snapshot.Metadata(newTV) != nil)
		}
		return snapshot, toURI, change
	}
	// isRecorded reports whether s records dir as new.
	isRecorded := func(s *Snapshot, dir string) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.newPackageDirs.Contains(dir)
	}
	// metadataLoads calls MetadataForFile(uri, true) and returns the
	// number of loads it ran.
	metadataLoads := func(t *testing.T, s *Snapshot, uri protocol.DocumentURI) uint64 {
		t.Helper()
		before := atomic.LoadUint64(&loadID)
		if _, err := s.MetadataForFile(t.Context(), uri, true); err != nil {
			t.Fatal(err)
		}
		return atomic.LoadUint64(&loadID) - before
	}
	// marks returns the packages that s marks 'shouldLoad'.
	marks := func(s *Snapshot) []PackageID {
		s.mu.Lock()
		defer s.mu.Unlock()
		var ids []PackageID
		for id := range s.shouldLoad.All() {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		return ids
	}

	t.Run("workspace reload", func(t *testing.T) {
		s, _, _ := setup(t)

		if err := s.awaitLoaded(t.Context()); err != nil {
			t.Fatal(err)
		}
		if s.Metadata(newTV) == nil {
			t.Errorf("after the workspace reload, %q is unknown", newTV)
		}
	})

	// MetadataForFile loads the recorded directory, not the workspace or
	// the file: the directory is forgotten, but not testdata, its external
	// test package is loaded, and the unrelated package stays marked.
	for _, removeIntermediateTestVariants := range []bool{false, true} {
		t.Run(fmt.Sprintf("MetadataForFile/%t", removeIntermediateTestVariants), func(t *testing.T) {
			s, toURI, _ := setup(t)
			uri := toURI("n/n.go")
			xtestBefore := s.Metadata(newXTest) != nil

			mps, err := s.MetadataForFile(t.Context(), uri, removeIntermediateTestVariants)
			if err != nil {
				t.Fatal(err)
			}
			var got []PackageID
			for _, mp := range mps {
				got = append(got, mp.ID)
			}
			if diff := cmp.Diff([]PackageID{newPkg, newTV}, got); diff != "" {
				t.Errorf("MetadataForFile(n.go, %t) mismatch (-want +got):\n%s", removeIntermediateTestVariants, diff)
			}
			s.mu.Lock()
			recorded := s.newPackageDirs.Contains(uri.DirPath())
			otherRecorded := s.newPackageDirs.Contains(toURI("testdata").Path())
			_, marked := s.shouldLoad.Get(otherPkg)
			s.mu.Unlock()
			if recorded || !otherRecorded || !marked {
				t.Errorf("after MetadataForFile(n.go, %t): directories n, testdata recorded = %t, %t, %q marked = %t, want false, true, true",
					removeIntermediateTestVariants, recorded, otherRecorded, otherPkg, marked)
			}
			if xtest := s.Metadata(newXTest) != nil; xtestBefore || !xtest {
				t.Errorf("%q known before and after MetadataForFile(n.go, %t) = %t, %t, want false, true",
					newXTest, removeIntermediateTestVariants, xtestBefore, xtest)
			}
		})
	}

	// A recorded directory that is not part of the workspace is not
	// loaded, but it is forgotten, as in reloadWorkspace.
	t.Run("MetadataForFile/testdata", func(t *testing.T) {
		s, toURI, _ := setup(t)
		uri := toURI("testdata/t.go")
		// A load of t.go gives it a package, so MetadataForFile checks
		// its directory.
		if err := s.load(t.Context(), NoNetwork, fileLoadScope(uri)); err != nil {
			t.Fatal(err)
		}
		if !isRecorded(s, uri.DirPath()) {
			t.Fatal("after loading t.go, directory testdata is not recorded; the test does not reach the case")
		}

		loads := metadataLoads(t, s, uri)
		if recorded := isRecorded(s, uri.DirPath()); loads != 0 || recorded {
			t.Errorf("MetadataForFile(t.go) ran %d loads, directory testdata recorded = %t after it, want 0, false", loads, recorded)
		}
	})

	// A directory whose load fails is forgotten too, so the next call
	// does not load it again.
	t.Run("MetadataForFile/failed load", func(t *testing.T) {
		s, toURI, _ := setup(t)
		uri := toURI("n/n.go")
		// go list fails on a broken go.mod. The change is not reported,
		// so the snapshot still records directory n.
		if err := os.WriteFile(toURI("go.mod").Path(), []byte("broken\n"), 0666); err != nil {
			t.Fatal(err)
		}

		first := metadataLoads(t, s, uri)
		if s.Metadata(newTV) != nil {
			t.Fatalf("the load of directory n did not fail: %q is known; the test does not reach the case", newTV)
		}
		second := metadataLoads(t, s, uri)
		if recorded := isRecorded(s, uri.DirPath()); first != 1 || second != 0 || recorded {
			t.Errorf("two calls of MetadataForFile(n.go) ran %d, %d loads, directory n recorded = %t after them, want 1, 0, false",
				first, second, recorded)
		}
	})

	// When the in-package test variant of n is marked too, the load of the
	// directory replaces the load of n.go: one load restores the variant
	// and also loads the external test package.
	t.Run("MetadataForFile/marked", func(t *testing.T) {
		s, toURI, change := setup(t)
		ctx := t.Context()
		uri := toURI("n/n.go")
		// A load of n.go restores n's test variant and keeps directory n
		// recorded. A change to n's imports marks n and its variant, and a
		// load of use.go restores n alone.
		if err := s.load(ctx, NoNetwork, fileLoadScope(uri)); err != nil {
			t.Fatal(err)
		}
		s = change(map[string]string{"n/n.go": "package n\n\nimport _ \"fmt\"\n\nfunc N() int { return 2 }\n"})
		if err := s.load(ctx, NoNetwork, fileLoadScope(toURI("use/use.go"))); err != nil {
			t.Fatal(err)
		}
		if !isRecorded(s, uri.DirPath()) || !slices.Contains(marks(s), newTV) || s.Metadata(newXTest) != nil {
			t.Fatalf("after loading use.go: directory n recorded = %t, marked %q, %q known = %t, want true, %q among them, false; the test does not reach the case",
				isRecorded(s, uri.DirPath()), marks(s), newXTest, s.Metadata(newXTest) != nil, newTV)
		}

		loads := metadataLoads(t, s, uri)
		recorded := isRecorded(s, uri.DirPath())
		if xtest := s.Metadata(newXTest) != nil; loads != 1 || recorded || !slices.Equal(marks(s), []PackageID{otherPkg}) || !xtest {
			t.Errorf("MetadataForFile(n.go) ran %d loads, directory n recorded = %t, marked %q, %q known = %t after it, want 1, false, [%q], true",
				loads, recorded, marks(s), newXTest, xtest, otherPkg)
		}
	})

	// When the only in-package test file of n is deleted, its test variant
	// stays marked, though no load can restore it. As a load of n.go does,
	// the load of the directory clears the mark, so that the next call
	// does not load n.go.
	t.Run("MetadataForFile/deleted test file", func(t *testing.T) {
		s, toURI, change := setup(t)
		ctx := t.Context()
		uri := toURI("n/n.go")
		// A load of n.go makes n's test variant known and keeps directory n
		// recorded. Deleting n_test.go marks n and its variant, and a load
		// of use.go restores n alone.
		if err := s.load(ctx, NoNetwork, fileLoadScope(uri)); err != nil {
			t.Fatal(err)
		}
		s = change(map[string]string{"n/n_test.go": ""})
		if err := s.load(ctx, NoNetwork, fileLoadScope(toURI("use/use.go"))); err != nil {
			t.Fatal(err)
		}
		if !isRecorded(s, uri.DirPath()) || s.Metadata(newPkg) == nil || !slices.Contains(marks(s), newTV) {
			t.Fatalf("after loading use.go: directory n recorded = %t, %q known = %t, marked %q, want true, true, %q among them; the test does not reach the case",
				isRecorded(s, uri.DirPath()), newPkg, s.Metadata(newPkg) != nil, marks(s), newTV)
		}
		// A load of another directory keeps the mark.
		s.clearShouldLoad(dirLoadScope(toURI("o").Path()))
		if !slices.Contains(marks(s), newTV) {
			t.Errorf("after a load of directory o, %q is no longer marked", newTV)
		}

		first := metadataLoads(t, s, uri)
		marked := marks(s)
		second := metadataLoads(t, s, uri)
		if first != 1 || !slices.Equal(marked, []PackageID{otherPkg}) || second != 0 {
			t.Errorf("two calls of MetadataForFile(n.go) ran %d loads, marked %q, then %d loads, want 1, [%q], 0",
				first, marked, second, otherPkg)
		}

		// A load of the directory keeps the mark of an intermediate test
		// variant of n, which only a workspace reload restores.
		const itv = "example.com/a/n [example.com/a/o.test]"
		s.mu.Lock()
		s.shouldLoad.Set(itv, []PackagePath{newPkg, otherPkg}, nil)
		s.mu.Unlock()
		s.clearShouldLoad(dirLoadScope(uri.DirPath()))
		if !slices.Contains(marks(s), itv) {
			t.Errorf("after a load of directory n, %q is no longer marked", itv)
		}
	})

	// A file with no package is loaded itself, not its recorded directory:
	// a load of the directory would not give a package to a standalone
	// file.
	t.Run("MetadataForFile/standalone", func(t *testing.T) {
		s, toURI, change := setup(t)
		s = change(map[string]string{"s/s.go": "//go:build ignore\n\npackage main\n\nfunc main() {}\n"})
		uri := toURI("s/s.go")
		if !isRecorded(s, uri.DirPath()) {
			t.Fatal("after creating s.go, directory s is not recorded; the test does not reach the case")
		}

		mps, err := s.MetadataForFile(t.Context(), uri, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(mps) == 0 {
			t.Error("MetadataForFile(s.go) found no package")
		}
	})

	// A directory whose load is cancelled stays recorded.
	t.Run("MetadataForFile/cancelled", func(t *testing.T) {
		s, toURI, _ := setup(t)
		uri := toURI("n/n.go")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		// The exporter is global to the process: no test of this package
		// may run in parallel with this one.
		event.SetExporter(func(ctx context.Context, _ core.Event, lm label.Map) context.Context {
			if keys.Start.Get(lm) == "cache.snapshot.load" {
				cancel()
			}
			return ctx
		})
		defer event.SetExporter(nil)

		before := atomic.LoadUint64(&loadID)
		_, err := s.MetadataForFile(ctx, uri, true)
		if loads := atomic.LoadUint64(&loadID) - before; loads != 1 || !errors.Is(err, context.Canceled) {
			t.Fatalf("MetadataForFile(n.go) ran %d loads and returned %v, want 1, %v; the test does not reach the case", loads, err, context.Canceled)
		}
		if !isRecorded(s, uri.DirPath()) {
			t.Error("after a cancelled MetadataForFile(n.go), directory n is not recorded")
		}
	})
}
