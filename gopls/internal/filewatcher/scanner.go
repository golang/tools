// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package filewatcher

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/tools/gopls/internal/protocol"
)

// A Scanner detects file changes on demand, by comparing the state of a set of
// directories with their state at the previous scan.
//
// Unlike a [Watcher], it uses no resources between scans, and its results are
// up to date when Scan returns. It suits clients that only need to observe
// changes at well-defined moments, such as the start of a request.
//
// A Scanner compares file sizes and modification times, so it may miss changes
// that occur within the time resolution of the file system.
//
// The zero Scanner is ready to use. It is safe for concurrent use.
type Scanner struct {
	mu    sync.Mutex
	files fileState // by absolute path
}

// Add records the state of Go-related files in dirs, without reporting them.
// It does not affect files whose state is already known.
//
// The keys of dirs are absolute paths. The values indicate whether to include
// subdirectories, except those that are unlikely to contain relevant Go files
// (see [skipDir]). A key may also be the path of a file that need not exist, to
// scan only that file.
func (s *Scanner) Add(dirs map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	files := readState(dirs)
	maps.Copy(files, s.files) // existing entries take precedence
	s.files = files
}

// Scan returns the changes to Go-related files in dirs since their state was
// last recorded. See [Scanner.Add] for the meaning of dirs.
//
// Files whose state was not known are reported as created. Files that are not
// in dirs are forgotten, and reported only if they no longer exist.
func (s *Scanner) Scan(dirs map[string]bool) []protocol.FileEvent {
	s.mu.Lock()
	defer s.mu.Unlock()

	files := readState(dirs)

	var events []protocol.FileEvent
	add := func(typ protocol.FileChangeType, path string) {
		events = append(events, protocol.FileEvent{URI: protocol.URIFromPath(path), Type: typ})
	}
	for path, info := range files {
		if old, ok := s.files[path]; !ok {
			add(protocol.Created, path)
		} else if info != old {
			add(protocol.Changed, path)
		}
	}
	for path, info := range s.files {
		if _, ok := files[path]; !ok {
			if fi, err := os.Stat(path); errors.Is(err, fs.ErrPermission) {
				files[path] = info // may still exist
			} else if err != nil || !fi.Mode().IsRegular() {
				add(protocol.Deleted, path)
			}
		}
	}
	s.files = files
	return events
}

// readState returns the state of Go-related files in dirs. See [Scanner.Add].
func readState(dirs map[string]bool) fileState {
	files := make(fileState)
	visited := make(map[string]bool) // directories whose subtree was visited
	for dir, recursive := range dirs {
		dir = filepath.Clean(dir)
		if info, err := os.Stat(dir); err == nil && info.Mode().IsRegular() {
			files[dir] = fileInfo{ModTime: info.ModTime().UnixNano(), Size: info.Size()}
			continue
		}
		// The trailing separator causes WalkDir to follow dir if it is a symlink.
		root := strings.TrimSuffix(dir, string(filepath.Separator)) + string(filepath.Separator)

		filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error { // the callback returns no errors
			if err != nil {
				return nil // ignore permission errors and disappearing files
			}
			if d.IsDir() {
				if path != root && (!recursive || skipDir(d.Name())) {
					return filepath.SkipDir
				}
				if recursive {
					if path := filepath.Clean(path); visited[path] {
						return filepath.SkipDir // dirs may be nested
					} else {
						visited[path] = true
					}
				}
				return nil
			}
			if skipFile(d.Name()) && d.Name() != "modules.txt" { // in vendor
				return nil
			}
			info, err := d.Info()
			if err == nil && d.Type()&fs.ModeSymlink != 0 {
				info, err = os.Stat(path)
			}
			if err == nil && info.Mode().IsRegular() {
				files[path] = fileInfo{ModTime: info.ModTime().UnixNano(), Size: info.Size()}
			}
			return nil
		})
	}
	return files
}
