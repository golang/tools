// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cache

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/tools/gopls/internal/file"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/settings"
	"golang.org/x/tools/gopls/internal/test/integration/fake"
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

	t.Run("first test file", func(t *testing.T) {
		// Creating a package's first test file leaves no prior test variant to
		// mark (golang/go#83939). Loading an importer restores the ordinary
		// package only as a dependency (without tests), so its shouldLoad mark
		// must remain until the package itself is loaded.
		files := map[string]string{
			"go.mod":     "module example.com/a\ngo 1.18\n",
			"hub/hub.go": "package hub\n\nfunc Pulse() int { return 1 }\n",
			"use/use.go": "package use\n\nimport \"example.com/a/hub\"\n\nvar _ = hub.Pulse()\n",
		}
		s, toURI := setupWith(t, files, nil, func(toURI func(string) protocol.DocumentURI) file.Modification {
			uri := toURI("hub/hub_test.go")
			if err := os.WriteFile(uri.Path(), []byte("package hub\n\nvar _ = Pulse()\n"), 0o666); err != nil {
				t.Fatal(err)
			}
			return file.Modification{URI: uri, Action: file.Create, OnDisk: true, Version: -1}
		})

		metadataIDs(t, s, toURI("use/use.go"), true)
		if !marked(s, hubPkg) {
			t.Fatalf("after loading use.go, %q is no longer marked for reloading", hubPkg)
		}
		hub := toURI("hub/hub.go")
		check(t, s, hub, true, []PackageID{hubPkg, hubTV})
		if marked(s, hubPkg) {
			t.Errorf("after loading hub.go, %q is still marked for reloading", hubPkg)
		}
		checkNoLoad(t, s, hub, true)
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

func TestMetadataForPath(t *testing.T) {
	testenv.NeedsExec(t)
	t.Setenv("GOPACKAGESDRIVER", "off")

	files := map[string]string{
		"go.mod":              "module example.com/a\ngo 1.21\n",
		"a.go":                "package a\n",
		"later/go.mod":        "module example.com/later\ngo 1.21\n",
		"later/later.go":      "package later\nfunc F() {}\n",
		"later/later_test.go": "package later_test\nimport _ \"example.com/missingtestdep\"\n",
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
	_, snapshot, release, err := session.NewView(ctx, folder)
	if err != nil {
		t.Fatal(err)
	}
	releaseSnapshot := func() {
		if release != nil {
			release()
			release = nil
		}
	}
	defer releaseSnapshot()
	if err := snapshot.awaitLoaded(ctx); err != nil {
		t.Fatal(err)
	}

	// Reserved go-list patterns, builtin, and invalid paths do not trigger loads.
	for _, bad := range []PackagePath{"", ".", "./foo", "/abs", "a/../b", "a b", "file=a.go", "all", "std", "cmd", "tool", "work", "builtin", "a/...", "a...b"} {
		before := atomic.LoadUint64(&loadID)
		mps, err := snapshot.MetadataForPath(ctx, bad)
		if err != nil || len(mps) != 0 {
			t.Errorf("MetadataForPath(%q) = (%v, %v), want (nil, nil)", bad, mps, err)
		}
		if _, err := snapshot.NarrowestMetadataForPath(ctx, bad); !errors.Is(err, ErrNoPackageMetadata) {
			t.Errorf("NarrowestMetadataForPath(%q) err = %v, want ErrNoPackageMetadata", bad, err)
		}
		if loads := atomic.LoadUint64(&loadID) - before; loads != 0 {
			t.Errorf("path %q triggered %d loads, want 0", bad, loads)
		}
	}
	if mps := snapshot.MetadataGraph().ForPackagePath["fmt"]; len(mps) != 0 {
		t.Fatalf("fmt unexpectedly loaded before query: %v", mps)
	}

	// Unimported stdlib package loads once on demand and is reused thereafter.
	before := atomic.LoadUint64(&loadID)
	mps, err := snapshot.MetadataForPath(ctx, "fmt")
	if err != nil || len(mps) != 1 || mps[0].PkgPath != "fmt" {
		t.Fatalf("MetadataForPath(fmt) = (%v, %v), want [fmt]", mps, err)
	}
	if loads := atomic.LoadUint64(&loadID) - before; loads != 1 {
		t.Errorf("first MetadataForPath(fmt) triggered %d loads, want 1", loads)
	}
	before = atomic.LoadUint64(&loadID)
	if mps, err := snapshot.MetadataForPath(ctx, "fmt"); err != nil || len(mps) != 1 {
		t.Fatalf("second MetadataForPath(fmt) = (%v, %v), want [fmt]", mps, err)
	}
	if loads := atomic.LoadUint64(&loadID) - before; loads != 0 {
		t.Errorf("second MetadataForPath(fmt) triggered %d loads, want 0", loads)
	}

	// Missing package loads once and is cached in nonloadablePaths.
	before = atomic.LoadUint64(&loadID)
	if _, err := snapshot.NarrowestMetadataForPath(ctx, "example.com/later"); !errors.Is(err, ErrNoPackageMetadata) {
		t.Fatalf("NarrowestMetadataForPath(later) err = %v, want ErrNoPackageMetadata", err)
	}
	if loads := atomic.LoadUint64(&loadID) - before; loads != 1 {
		t.Errorf("first miss triggered %d loads, want 1", loads)
	}
	before = atomic.LoadUint64(&loadID)
	if _, err := snapshot.NarrowestMetadataForPath(ctx, "example.com/later"); !errors.Is(err, ErrNoPackageMetadata) {
		t.Fatalf("cached miss err = %v, want ErrNoPackageMetadata", err)
	}
	if loads := atomic.LoadUint64(&loadID) - before; loads != 0 {
		t.Errorf("cached miss triggered %d loads, want 0", loads)
	}

	// A metadata-affecting Go file edit clears nonloadablePaths.
	releaseSnapshot()
	if _, err := session.DidModifyFiles(ctx, []file.Modification{{
		URI:        toURI("a.go"),
		Action:     file.Open,
		Version:    1,
		Text:       []byte("package a\nimport _ \"fmt\"\n"),
		LanguageID: "go",
	}}); err != nil {
		t.Fatal(err)
	}
	snapshot, release, err = session.Views()[0].Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.nonloadablePaths.Contains("example.com/later") {
		t.Errorf("nonloadablePaths was not cleared after metadata-affecting edit")
	}

	// Re-populate nonloadablePaths, then update go.mod to require/replace
	// example.com/later (whose _test.go imports a missing dep, verifying
	// on-demand loading skips tests).
	if _, err := snapshot.NarrowestMetadataForPath(ctx, "example.com/later"); !errors.Is(err, ErrNoPackageMetadata) {
		t.Fatalf("re-populated miss err = %v, want ErrNoPackageMetadata", err)
	}
	releaseSnapshot()
	newGoMod := "module example.com/a\ngo 1.21\nrequire example.com/later v0.0.0\nreplace example.com/later => ./later\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(newGoMod), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := session.DidModifyFiles(ctx, []file.Modification{{
		URI:    toURI("go.mod"),
		Action: file.Change,
		OnDisk: true,
	}}); err != nil {
		t.Fatal(err)
	}
	snapshot, release, err = session.Views()[0].Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if err := snapshot.awaitLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	if mps := snapshot.MetadataGraph().ForPackagePath["example.com/later"]; len(mps) != 0 {
		t.Fatalf("later unexpectedly loaded as workspace package: %v", mps)
	}
	mp, err := snapshot.NarrowestMetadataForPath(ctx, "example.com/later")
	if err != nil || mp.PkgPath != "example.com/later" {
		t.Fatalf("NarrowestMetadataForPath(later) after go.mod update = (%v, %v), want example.com/later", mp, err)
	}
	if mps := snapshot.MetadataGraph().ForPackagePath["example.com/later"]; len(mps) != 1 {
		t.Errorf("got %d metadata packages for example.com/later, want 1 (no test variant)", len(mps))
	}
}

// TestNewPackageDirs checks that a change on disk to a closed Go file with
// no known package records its directory, and that the next workspace
// reload loads the recorded directories that are part of the workspace,
// with the test variants of their packages, and forgets them all
// (golang/go#83278).
func TestNewPackageDirs(t *testing.T) {
	testenv.NeedsExec(t)
	t.Setenv("GOPACKAGESDRIVER", "off")

	// The workspace has no package yet. Its second module lies below a
	// directory that go list skips in the first.
	dir := writeFiles(t, map[string]string{
		"go.work":            "go 1.21\n\nuse .\nuse ./_examples/b\n",
		"go.mod":             "module example.com/a\ngo 1.21\nignore ./ignored\n",
		"_examples/b/go.mod": "module example.com/b\ngo 1.21\n",
	})
	toURI := func(name string) protocol.DocumentURI {
		return protocol.URIFromPath(filepath.Join(dir, name))
	}

	ctx := t.Context()
	session := NewSession(ctx, New(nil))
	defer session.Shutdown(ctx)

	opts := settings.DefaultOptions()
	if _, errs := opts.Set(map[string]any{"directoryFilters": []any{"-excluded"}}); len(errs) > 0 {
		t.Fatal(errs)
	}
	env, err := FetchGoEnv(ctx, toURI(""), opts)
	if err != nil {
		t.Fatal(err)
	}
	view, snapshot, release, err := session.NewView(ctx, &Folder{Dir: toURI(""), Name: "a", Options: opts, Env: *env})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { release() }()
	if err := snapshot.awaitLoaded(ctx); err != nil {
		t.Fatal(err)
	}

	// modify reports the modifications and sets snapshot to the result.
	modify := func(mods ...file.Modification) {
		t.Helper()
		if _, err := session.DidModifyFiles(ctx, mods); err != nil {
			t.Fatal(err)
		}
		release()
		if snapshot, release, err = view.Snapshot(); err != nil {
			t.Fatal(err)
		}
	}
	// write writes the files and reports them as changed on disk.
	write := func(files map[string]string) {
		t.Helper()
		var mods []file.Modification
		for name, content := range files {
			uri := toURI(name)
			if err := os.MkdirAll(filepath.Dir(uri.Path()), 0777); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(uri.Path(), []byte(content), 0666); err != nil {
				t.Fatal(err)
			}
			mods = append(mods, file.Modification{URI: uri, Action: file.Change, OnDisk: true})
		}
		modify(mods...)
	}
	// recorded reports an error unless snapshot records exactly the
	// directories want, relative to the workspace root.
	recorded := func(want ...string) {
		t.Helper()
		var got []string
		snapshot.mu.Lock()
		for d := range snapshot.newPackageDirs.All() {
			rel, _ := filepath.Rel(dir, d)
			got = append(got, filepath.ToSlash(rel))
		}
		snapshot.mu.Unlock()
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("recorded directories are %q, want %q", got, want)
		}
	}
	// reload awaits the workspace reload, which must run one load and
	// forget every recorded directory.
	reload := func() {
		t.Helper()
		before := atomic.LoadUint64(&loadID)
		if err := snapshot.awaitLoaded(ctx); err != nil {
			t.Fatal(err)
		}
		if loads := atomic.LoadUint64(&loadID) - before; loads != 1 {
			t.Errorf("the workspace reload ran %d loads, want 1", loads)
		}
		recorded()
	}
	// known reports whether a package of snapshot contains the file.
	known := func(name string) bool {
		snapshot.mu.Lock()
		defer snapshot.mu.Unlock()
		return len(snapshot.meta.ForFile[toURI(name)]) > 0
	}

	// The reload loads the first package of a module, with its test variant.
	write(map[string]string{"p/p.go": "package p\n", "p/p_test.go": "package p\n"})
	recorded("p")
	reload()
	if snapshot.Metadata("example.com/a/p [example.com/a/p.test]") == nil {
		t.Error("after the reload, the test variant of p is unknown")
	}

	// A directory that go list skips is recorded, but not loaded. The
	// reload forgets it, without a load.
	write(map[string]string{"testdata/t.go": "package t\n"})
	recorded("testdata")
	before := atomic.LoadUint64(&loadID)
	if err := snapshot.awaitLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	if loads := atomic.LoadUint64(&loadID) - before; loads != 0 {
		t.Errorf("the reload of a skipped directory ran %d loads, want 0", loads)
	}
	recorded()

	// A file in the directory of a known package, or excluded by the
	// directory filters, is not recorded, nor is an open file, which is
	// loaded by its URI. A directory of the second module is loaded,
	// although go list skips _examples in the first. A directory named
	// vendor is loaded, but none below it. The same load reloads the known
	// package.
	write(map[string]string{
		"p/new.go":           "package p\n",
		"excluded/e.go":      "package e\n",
		"q/q.go":             "package q\n",
		"q/_q.go":            "package q\n",
		"_examples/b/c/c.go": "package c\n",
		"_tools/t.go":        "package t\n",
		"ignored/i.go":       "package i\n",
		"q/vendor/v.go":      "package vendor\n",
		"q/vendor/d/d.go":    "package d\n",
		"use/use.go":         "package use\n\nimport _ \"example.com/a/n\"\n", // n is missing
	})
	modify(file.Modification{URI: toURI("o/o.go"), Action: file.Open, Version: 1, Text: []byte("package o\n"), LanguageID: "go"})
	modify(file.Modification{URI: toURI("q/_q.go"), Action: file.Open, Version: 1, Text: []byte("package q\n"), LanguageID: "go"})
	recorded("_examples/b/c", "_tools", "ignored", "q", "q/vendor", "q/vendor/d", "use")
	reload()
	for name, wantKnown := range map[string]bool{
		"p/new.go": true, "q/q.go": true, "_examples/b/c/c.go": true, "use/use.go": true,
		"testdata/t.go": false, "_tools/t.go": false, "ignored/i.go": false, "excluded/e.go": false,
		"q/vendor/v.go": true, "q/vendor/d/d.go": false,
	} {
		if got := known(name); got != wantKnown {
			t.Errorf("after the reload, %s has a package: %t, want %t", name, got, wantKnown)
		}
	}

	// An open file may be closed before anything loaded it by its URI. The
	// reload after the close loads its directory, if the file is on disk.
	write(map[string]string{"o/o.go": "package o\n"})
	modify(file.Modification{URI: toURI("o/o.go"), Action: file.Close})
	reload()
	if !known("o/o.go") {
		t.Error("after the reload, o/o.go has no package")
	}

	// Closing a file in the directory of a known package records nothing.
	modify(file.Modification{URI: toURI("q/_q.go"), Action: file.Close})
	recorded()

	// A change to a file excluded from the build records its directory
	// only if it may have made the file part of the build.
	const excluded = "//go:build ignore\n\npackage x\n"
	write(map[string]string{"x/x.go": excluded})
	recorded("x")
	reload()
	write(map[string]string{"x/x.go": excluded + "\nfunc _() {}\n"})
	recorded()
	write(map[string]string{"x/x.go": "package x\n"})
	recorded("x")
	reload()

	// A load of an importer can make a new package known as a dependency
	// only, before the reload. The reload still loads its directory, with
	// the package's test variant.
	write(map[string]string{"n/n.go": "package n\n", "n/n_test.go": "package n\n"})
	if _, err := snapshot.MetadataForFile(ctx, toURI("use/use.go"), true); err != nil {
		t.Fatal(err)
	}
	const nTV = "example.com/a/n [example.com/a/n.test]"
	if snapshot.Metadata("example.com/a/n") == nil || snapshot.Metadata(nTV) != nil {
		t.Fatal("after loading use.go, n is not known as a dependency only; the test does not reach the case")
	}
	recorded("n")
	reload()
	if snapshot.Metadata(nTV) == nil {
		t.Errorf("after the reload, %q is unknown", nTV)
	}

	// The command-line-arguments package of a file excluded from the
	// build does not count as a known package of its directory.
	// It does count for the file itself, so closing the file records nothing.
	modify(file.Modification{URI: toURI("g/gen.go"), Action: file.Open, Version: 1, Text: []byte("//go:build ignore\n\npackage main\n"), LanguageID: "go"})
	write(map[string]string{"g/gen.go": "//go:build ignore\n\npackage main\n"})
	if _, err := snapshot.MetadataForFile(ctx, toURI("g/gen.go"), true); err != nil {
		t.Fatal(err)
	}
	modify(file.Modification{URI: toURI("g/gen.go"), Action: file.Close})
	recorded()
	write(map[string]string{"g/g.go": "package g\n"})
	reload()
	if !known("g/g.go") {
		t.Error("after the reload, g/g.go has no package")
	}

	// A change to go.mod on disk reinitializes the workspace. A new
	// directory is then loaded by the initial workspace load, not again by
	// the reload.
	write(map[string]string{"go.mod": "module example.com/a\ngo 1.21\nignore ./ignored\n// changed\n", "r/r.go": "package r\n"})
	reload()
}
