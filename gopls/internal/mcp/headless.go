// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mcp

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/gopls/internal/cache"
	"golang.org/x/tools/gopls/internal/file"
	"golang.org/x/tools/gopls/internal/filewatcher"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/internal/event"
)

// Headless maintains a gopls session that has no LSP client, and so is not
// told which folders are in use or which files have changed.
//
// Instead of watching the file system, it checks for changes at the start of
// each tool call. Watching is costly: on kqueue-based systems it holds a file
// descriptor for every file (golang/go#76291).
type Headless struct {
	mu      sync.Mutex // serializes changes to the session
	scanner filewatcher.Scanner

	// written holds created or changed Go files whose packages may not be loaded.
	// It has its own mutex because it is used while holding a snapshot, whereas
	// mu is held while waiting for the server, whose shutdown awaits snapshots.
	writtenMu sync.Mutex
	written   map[*cache.View][]protocol.DocumentURI
}

// NewHeadless returns a Headless for a session that will be created in dir.
//
// It must be called before the session is created, so that no file changes
// are missed while the session loads.
func NewHeadless(dir string) *Headless {
	h := &Headless{written: make(map[*cache.View][]protocol.DocumentURI)}
	switch mod, work := findModFiles(dir, findsGoWork(os.Getenv("GOWORK"))); {
	case work != "":
		h.scanner.Add(workspaceDirs(work))
	case mod != "":
		h.scanner.Add(moduleDirs(mod))
	default:
		h.scanner.Add(map[string]bool{dir: false})
	}
	return h
}

// refresh informs the session of file changes since the previous refresh.
func (h *Headless) refresh(ctx context.Context, session *cache.Session) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	// A missing folder would prevent the session from updating any view.
	for _, v := range session.Views() {
		dir := v.Folder().Dir
		if info, err := os.Stat(dir.Path()); errors.Is(err, fs.ErrPermission) || err == nil && info.IsDir() {
			continue
		}
		if session.HasView(dir) {
			session.RemoveView(ctx, dir)
		}
	}

	// A change to a go.mod or go.work file may add directories to the workspace,
	// so repeat until there are no changes. The limit is arbitrary: it avoids
	// looping while another process is writing files.
	var written []protocol.DocumentURI // Go files
	for range 3 {
		events := h.scanner.Scan(viewDirs(session.Views()))
		if len(events) == 0 {
			break
		}
		// Once scanned, changes must reach the session even if the call is cancelled.
		if _, err := session.DidModifyFiles(context.WithoutCancel(ctx), file.EventsToModifications(events)); err != nil {
			return err
		}
		for _, e := range events {
			if e.Type != protocol.Deleted && strings.HasSuffix(string(e.URI), ".go") {
				written = append(written, e.URI)
			}
		}
	}

	// A new go.work file may cause the views of several folders to become views
	// of the same workspace. Keep the first. (An explicit GOWORK applies to all
	// folders, even if they are not in the workspace.)
	works := make(map[protocol.DocumentURI]bool)
	for _, v := range session.Views() {
		if v.Type() == cache.GoWorkView && findsGoWork(v.Folder().Env.ExplicitGOWORK) {
			if works[v.GoWork()] {
				session.RemoveView(ctx, v.Folder().Dir)
			}
			works[v.GoWork()] = true
		}
	}

	// Record the Go files for loadNewPackages.
	views := session.Views()
	h.writtenMu.Lock()
	defer h.writtenMu.Unlock()
	maps.DeleteFunc(h.written, func(v *cache.View, _ []protocol.DocumentURI) bool {
		return !slices.Contains(views, v)
	})
	for _, uri := range written {
		relevant, err := cache.RelevantViews(context.WithoutCancel(ctx), session, uri, views)
		if err != nil {
			return err
		}
		for _, v := range relevant {
			if v.Type() == cache.GoModView || v.Type() == cache.GoWorkView {
				h.written[v] = append(h.written[v], uri)
			}
		}
	}
	return nil
}

// loadNewPackages loads packages in directories that didn't have a (buildable)
// package when the snapshot's view was loaded. The go command may be slow, so
// this doesn't block calls that use other views.
func (h *Headless) loadNewPackages(ctx context.Context, snapshot *cache.Snapshot) error {
	view := snapshot.View()
	h.writtenMu.Lock()
	uris := h.written[view]
	h.writtenMu.Unlock()
	if len(uris) == 0 {
		return nil
	}

	if err := snapshot.LoadNewPackages(ctx, uris); ctx.Err() != nil {
		return ctx.Err() // the next call will retry
	} else if err != nil {
		event.Error(ctx, "loading new packages", err) // for example, no buildable files
	}

	// If the session changed in the meantime, the current snapshot may lack the
	// packages. In that case, the next call will retry.
	current, release, err := view.Snapshot()
	if err != nil {
		return nil // view is shut down
	}
	release()
	if current == snapshot {
		h.writtenMu.Lock()
		defer h.writtenMu.Unlock()
		// Keep the files if there are more of them now.
		if now := h.written[view]; len(now) == len(uris) && &now[0] == &uris[0] {
			delete(h.written, view)
		}
	}
	return nil
}

// modify informs the session of file changes that were found by other means.
func (h *Headless) modify(ctx context.Context, session *cache.Session, mods []file.Modification) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := session.DidModifyFiles(ctx, mods)
	return err
}

// viewDirs returns the directories (and go.work files) to scan for changes that
// affect the views, in the form expected by [filewatcher.Scanner].
func viewDirs(views []*cache.View) map[string]bool {
	dirs := make(map[string]bool)
	for _, v := range views {
		switch v.Type() {
		case cache.GoModView, cache.GoWorkView:
			for _, mod := range v.ModFiles() {
				maps.Copy(dirs, moduleDirs(mod.Path()))
			}
			if findsGoWork(v.Folder().Env.ExplicitGOWORK) {
				// A new go.work file in a parent directory would change the view.
				for d := v.Folder().Dir.Path(); ; d = filepath.Dir(d) {
					if work := filepath.Join(d, "go.work"); !dirs[work] {
						dirs[work] = false
					}
					if d == filepath.Dir(d) {
						break
					}
				}
			}
			if work := v.GoWork(); work != "" {
				// Include modules that don't exist yet.
				for dir, recursive := range workspaceDirs(work.Path()) {
					dirs[dir] = dirs[dir] || recursive
				}
			}
		case cache.AdHocView:
			// Don't descend from a directory that is not in a module: it could be $HOME.
			if root := v.Root().Path(); !dirs[root] {
				dirs[root] = false
			}
		default:
			dirs[v.Root().Path()] = true
		}
	}
	return dirs
}

// addProject ensures that the session has a view of the module or workspace
// containing dir. It returns the go.mod or go.work file that identifies it, or
// "" if dir is not in a module, or is in a dependency of an existing view.
//
// This is the analogue of opening a file in an editor, which causes gopls to
// load the file's module even if it is not at the root of a workspace folder.
//
// TODO(golang/go#78668): a module that is excluded from an enclosing go.work
// file does not get its own view, because views are defined by folders.
func (h *Headless) addProject(ctx context.Context, session *cache.Session, server protocol.Server, dir string) (protocol.DocumentURI, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	views := session.Views()
	env := cache.GoEnv{ExplicitGOWORK: os.Getenv("GOWORK")}
	if len(views) > 0 { // false if the initial directory failed to load
		env = views[0].Folder().Env
	}
	mod, work := findModFiles(dir, findsGoWork(env.ExplicitGOWORK))
	if mod == "" && work == "" {
		return "", nil
	}

	// covering returns the first of mod and work that belongs to a view, or "".
	covering := func() (protocol.DocumentURI, error) {
		for _, name := range []string{mod, work} {
			if name == "" {
				continue
			}
			uri := protocol.URIFromPath(name)
			relevant, err := cache.RelevantViews(ctx, session, uri, session.Views())
			if err != nil {
				return "", err
			}
			if slices.ContainsFunc(relevant, func(v *cache.View) bool {
				switch v.Type() {
				case cache.GoPackagesDriverView:
					return true
				case cache.GoModView:
					return name == mod // may be relevant to a go.work file only by location
				case cache.GoWorkView:
					return name == mod || v.GoWork() == uri
				}
				return false // GOPATH and ad-hoc views don't know about modules
			}) {
				return uri, nil
			}
		}
		return "", nil
	}
	if uri, err := covering(); uri != "" || err != nil {
		return uri, err
	}

	// The files may belong to a view by another name, for example because of a
	// symbolic link.
	for _, name := range []string{mod, work} {
		for _, v := range views {
			for _, uri := range append(v.ModFiles(), v.GoWork()) {
				if name != "" && uri != "" && sameFile(name, uri.Path()) {
					return uri, nil
				}
			}
		}
	}

	// Dependencies belong to the views that import them.
	for _, lib := range []string{env.GOMODCACHE, env.GOROOT} {
		if lib != "" && protocol.URIFromPath(lib).Encloses(protocol.URIFromPath(dir)) {
			return "", nil
		}
	}

	root, dirs := filepath.Dir(mod), moduleDirs(mod)
	if work != "" {
		root = filepath.Dir(work)
		dirs = workspaceDirs(work)
	}
	// The session has at most one folder per directory, however it is spelled.
	for _, v := range views {
		if sameFile(root, v.Folder().Dir.Path()) {
			if v.Type() == cache.GoWorkView {
				return v.GoWork(), nil
			}
			return "", nil
		}
	}

	h.scanner.Add(dirs) // before loading, so that no changes are missed
	if err := server.DidChangeWorkspaceFolders(ctx, &protocol.DidChangeWorkspaceFoldersParams{
		Event: protocol.WorkspaceFoldersChangeEvent{
			Added: []protocol.WorkspaceFolder{{URI: string(protocol.URIFromPath(root)), Name: filepath.Base(root)}},
		},
	}); err != nil {
		return "", fmt.Errorf("loading %s: %w", root, err)
	}
	if ctx.Err() != nil {
		// Changes to the session wait for all views to load, so abandon this one.
		if dir := protocol.URIFromPath(root); session.HasView(dir) {
			session.RemoveView(ctx, dir)
		}
		return "", ctx.Err()
	}
	// The server reports a failure to create the view only to the LSP client.
	uri, err := covering()
	if err == nil && uri == "" && len(session.Views()) == len(views) {
		err = fmt.Errorf("failed to load %s", root)
	}
	return uri, err
}

// sameFile reports whether x and y exist and are the same file or directory.
func sameFile(x, y string) bool {
	xinfo, err := os.Stat(x)
	if err != nil {
		return false
	}
	yinfo, err := os.Stat(y)
	return err == nil && os.SameFile(xinfo, yinfo)
}

// findsGoWork reports whether the go command looks for a go.work file in parent
// directories, given the value of the GOWORK environment variable.
func findsGoWork(gowork string) bool {
	return gowork == "" || gowork == "auto"
}

// findModFiles returns the go.mod and (if useWork is set) go.work files that
// apply to dir, or "" for each that does not exist. A go.mod file above the
// go.work file does not apply.
func findModFiles(dir string, useWork bool) (mod, work string) {
	find := func(name string) string {
		for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
			file := filepath.Join(d, name)
			if info, err := os.Stat(file); err == nil && info.Mode().IsRegular() {
				return file
			}
			if d == filepath.Dir(d) {
				return ""
			}
		}
	}
	if useWork {
		work = find("go.work")
	}
	mod = find("go.mod")
	if len(filepath.Dir(mod)) < len(filepath.Dir(work)) && work != "" {
		mod = ""
	}
	return mod, work
}

// moduleDirs returns the directories to scan for changes that affect the main
// module defined by the go.mod file: see [viewDirs].
func moduleDirs(mod string) map[string]bool {
	root := filepath.Dir(mod)
	dirs := map[string]bool{root: true}
	if data, err := os.ReadFile(mod); err == nil {
		if f, err := modfile.Parse(mod, data, nil); err == nil {
			addReplaced(dirs, root, f.Replace)
		}
	}
	return dirs
}

// addReplaced adds to dirs the replacement directories in a file in root.
func addReplaced(dirs map[string]bool, root string, replace []*modfile.Replace) {
	for _, r := range replace {
		if r.New.Version == "" { // a directory
			dirs[absPath(root, r.New.Path)] = true
		}
	}
}

// absPath returns the absolute form of a path in a go.mod or go.work file in root.
func absPath(root, path string) string {
	path = filepath.FromSlash(path)
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	return filepath.Clean(path)
}

// workspaceDirs returns the directories to scan for changes that affect the
// workspace defined by the go.work file: see [viewDirs].
func workspaceDirs(work string) map[string]bool {
	root := filepath.Dir(work)
	dirs := map[string]bool{root: false, filepath.Join(root, "vendor"): true}
	data, err := os.ReadFile(work)
	if err != nil {
		return dirs
	}
	f, err := modfile.ParseWork(work, data, nil)
	if err != nil {
		return dirs // the view has no modules either
	}
	for _, use := range f.Use {
		maps.Copy(dirs, moduleDirs(filepath.Join(absPath(root, use.Path), "go.mod")))
	}
	addReplaced(dirs, root, f.Replace)
	return dirs
}
