// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mcp

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/tools/gopls/internal/cache"
	"golang.org/x/tools/gopls/internal/cache/metadata"
	"golang.org/x/tools/gopls/internal/file"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/settings"
	"golang.org/x/tools/internal/collection/set"
	"golang.org/x/tools/internal/moremaps"
)

//go:embed instructions.md
var Instructions string

// A handler implements various MCP tools for an LSP session.
type handler struct {
	session   *cache.Session
	lspServer protocol.Server
	headless  *Headless // nil if the session has an LSP client

	// recent is the go.mod or go.work file of the project most recently named by
	// a tool parameter. It is only set in headless mode, in which the initial
	// view may not contain Go code. (A URI outlives changes to the set of views.)
	recent atomic.Pointer[protocol.DocumentURI]
}

// Sessions is the interface used to access gopls sessions.
type Sessions interface {
	Session(id string) (*cache.Session, protocol.Server)
	FirstSession() (*cache.Session, protocol.Server)
	SetSessionExitFunc(func(string))
}

// Serve starts an MCP server serving at the input address.
//
// The server receives LSP session events on the specified channel, which the
// caller is responsible for closing. The server runs until the context is
// canceled.
//
// If the sessions have no LSP client, headless keeps them up to date;
// otherwise it is nil.
func Serve(ctx context.Context, address string, sessions Sessions, isDaemon bool, headless *Headless) error {
	if strings.HasPrefix(address, ":") {
		return fmt.Errorf("address %s implicitly binds all network interfaces; please use an explicit host such as 0.0.0.0 (all interfaces) or localhost (safer)", address)
	}

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	defer listener.Close()

	{
		kind := "server"
		if isDaemon {
			kind = "daemon"
		}

		log.Printf("Gopls MCP %s: listening on %s", kind, listener.Addr())
		defer log.Printf("Gopls MCP %s: exiting", kind)
	}

	svr := http.Server{
		Handler: HTTPHandler(sessions, isDaemon, headless),
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}

	// Run the server until cancellation.
	go func() {
		<-ctx.Done()
		svr.Close() // ignore error
	}()
	return svr.Serve(listener)
}

// StartStdIO starts an MCP server over stdio.
func StartStdIO(ctx context.Context, session *cache.Session, server protocol.Server, rpcLog io.Writer, headless *Headless) error {
	s := NewServer(session, server, headless)
	if rpcLog != nil {
		return s.Run(ctx, &mcp.LoggingTransport{
			Transport: &mcp.StdioTransport{},
			Writer:    rpcLog,
		})
	} else {
		return s.Run(ctx, &mcp.StdioTransport{})
	}

}

func HTTPHandler(sessions Sessions, isDaemon bool, headless *Headless) http.Handler {
	var (
		mu          sync.Mutex                         // lock for mcpHandlers.
		mcpHandlers = make(map[string]*mcp.SSEHandler) // map from lsp session ids to MCP sse handlers.
	)
	mux := http.NewServeMux()

	// In daemon mode, gopls serves mcp server at ADDRESS/sessions/$SESSIONID.
	// Otherwise, gopls serves mcp server at ADDRESS.
	if isDaemon {
		mux.HandleFunc("/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
			sessionID := r.PathValue("id")

			mu.Lock()
			handler, ok := mcpHandlers[sessionID]
			if !ok {
				if s, svr := sessions.Session(sessionID); s != nil {
					handler = mcp.NewSSEHandler(func(request *http.Request) *mcp.Server {
						return NewServer(s, svr, headless)
					}, nil)
					mcpHandlers[sessionID] = handler
				}
			}
			mu.Unlock()

			if handler == nil {
				http.Error(w, fmt.Sprintf("session %s not established", sessionID), http.StatusNotFound)
				return
			}

			handler.ServeHTTP(w, r)
		})
	} else {
		// TODO(hxjiang): should gopls serve only at a specific path?
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			// When not in daemon mode, gopls has at most one LSP session.
			_, handler, ok := moremaps.Arbitrary(mcpHandlers)
			if !ok {
				s, svr := sessions.FirstSession()
				handler = mcp.NewSSEHandler(func(request *http.Request) *mcp.Server {
					return NewServer(s, svr, headless)
				}, nil)
				mcpHandlers[s.ID()] = handler
			}
			mu.Unlock()

			if handler == nil {
				http.Error(w, "session not established", http.StatusNotFound)
				return
			}

			handler.ServeHTTP(w, r)
		})
	}
	sessions.SetSessionExitFunc(func(sessionID string) {
		mu.Lock()
		defer mu.Unlock()
		// TODO(rfindley): add a way to close SSE handlers (and therefore
		// close their transports). Otherwise, we leak JSON-RPC goroutines.
		delete(mcpHandlers, sessionID)
	})
	return mux
}

func NewServer(session *cache.Session, lspServer protocol.Server, headless *Headless) *mcp.Server {
	h := &handler{
		session:   session,
		lspServer: lspServer,
		headless:  headless,
	}
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "gopls", Version: "v1.0.0"}, nil)
	if headless != nil {
		mcpServer.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				if method == "tools/call" {
					if err := headless.refresh(ctx, session); err != nil {
						return nil, err
					}
				}
				return next(ctx, method, req)
			}
		})
	}

	defaultTools := []string{
		"go_workspace",
		"go_package_api",
		"go_diagnostics",
		"go_rename_symbol",
		"go_symbol_references",
		"go_search",
		"go_file_context",
		"go_vulncheck"}
	disabledTools := append(defaultTools,
		// The fileMetadata tool is redundant with fileContext.
		[]string{"go_file_metadata",
			// The context tool returns context for all imports, which can consume a
			// lot of tokens. Conservatively, rely on the model selecting the imports
			// to summarize using the outline tool.
			"go_context",
			// The fileDiagnosticsTool only returns diagnostics for the current file,
			// but often changes will cause breakages in other tools. The
			// workspaceDiagnosticsTool always returns breakages, and supports running
			// deeper diagnostics in selected files.
			"go_file_diagnostics",
			// The references tool requires a location, which models tend to get wrong.
			// The symbolic variant seems to be easier to get right, albeit less
			// powerful.
			"go_references",
		}...)
	var toolConfig map[string]bool // non-default settings
	// For testing, poke through to the gopls server to access its options,
	// and enable some of the disabled tools.
	if hasOpts, ok := lspServer.(interface{ Options() *settings.Options }); ok {
		toolConfig = hasOpts.Options().MCPTools
	}
	var tools []string
	for _, tool := range defaultTools {
		if enabled, ok := toolConfig[tool]; !ok || enabled {
			tools = append(tools, tool)
		}
	}
	// Disabled tools must be explicitly enabled.
	for _, tool := range disabledTools {
		if toolConfig[tool] {
			tools = append(tools, tool)
		}
	}
	for _, tool := range tools {
		addToolByName(mcpServer, h, tool)
	}

	return mcpServer
}

func addToolByName(mcpServer *mcp.Server, h *handler, name string) {
	switch name {
	case "go_context":
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name:        "go_context",
			Description: "Provide context for a region within a Go file",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, h.contextHandler)
	case "go_diagnostics":
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name: "go_diagnostics",
			Description: `Provides Go workspace diagnostics.

Checks for parse and build errors across the entire Go workspace. If provided,
"files" holds absolute paths for active files, on which additional linting is
performed.
`,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, h.workspaceDiagnosticsHandler)
	case "go_file_context":
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name:        "go_file_context",
			Description: "Summarizes a file's cross-file dependencies",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, h.fileContextHandler)
	case "go_file_diagnostics":
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name:        "go_file_diagnostics",
			Description: "Provides diagnostics for a Go file",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, h.fileDiagnosticsHandler)
	case "go_file_metadata":
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name:        "go_file_metadata",
			Description: "Provides metadata about the Go package containing the file",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, h.fileMetadataHandler)
	case "go_package_api":
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name:        "go_package_api",
			Description: "Provides a summary of a Go package API",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, h.outlineHandler)
	case "go_references":
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name:        "go_references",
			Description: "Provide the locations of references to a given object",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, h.referencesHandler)
	case "go_rename_symbol":
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name: "go_rename_symbol",
			Description: `Renames a symbol in the Go workspace

For example, given arguments {"file": "/path/to/foo.go", "symbol": "Foo", "new_name": "Bar"},
go_rename_symbol returns the edits necessary to rename the symbol "Foo" (located in the file foo.go) to
"Bar" across the Go workspace.`,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, h.renameSymbolHandler)
	case "go_search":
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name: "go_search",
			Description: `Search for symbols in the Go workspace.

Search for symbols using case-insensitive fuzzy search, which may match all or
part of the fully qualified symbol name. For example, the query 'foo' matches
Go symbols 'Foo', 'fooBar', 'futils.Oboe', 'github.com/foo/bar.Baz'.

Results are limited to 100 symbols.
`,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, h.searchHandler)
	case "go_symbol_references":
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name: "go_symbol_references",
			Description: `Provides the locations of references to a (possibly qualified)
package-level Go symbol referenced from the current file.

For example, given arguments {"file": "/path/to/foo.go", "symbol": "Foo"},
go_symbol_references returns references to the symbol "Foo" declared
in the current package.

Similarly, given arguments {"file": "/path/to/foo.go", "symbol": "lib.Bar"},
go_symbol_references returns references to the symbol "Bar" in the imported lib
package.

Finally, symbol references supports querying fields and methods: symbol
"T.M" selects the "M" field or method of the "T" type (or value), and "lib.T.M"
does the same for a symbol in the imported package "lib".
`,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, h.symbolReferencesHandler)
	case "go_workspace":
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name:        "go_workspace",
			Description: "Summarize the Go programming language workspace",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, h.workspaceHandler)
	case "go_vulncheck":
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name: "go_vulncheck",
			Description: `Runs a vulnerability check on the Go workspace.

	The check is performed on a given package pattern within a specified directory.
	If no directory is provided, it defaults to the workspace root.
	If no pattern is provided, it defaults to "./...".`,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, h.vulncheckHandler)
	}
}

// snapshot returns the best default snapshot to use for workspace queries.
func (h *handler) snapshot(ctx context.Context) (*cache.Snapshot, func(), error) {
	var project protocol.DocumentURI
	if uri := h.recent.Load(); uri != nil {
		project = *uri
	}
	return h.snapshotOf(ctx, project)
}

// snapshotOf returns the best snapshot for the project identified by a go.mod
// or go.work file, or if that is "", a default one.
func (h *handler) snapshotOf(ctx context.Context, project protocol.DocumentURI) (*cache.Snapshot, func(), error) {
	if project != "" {
		snapshot, release, err := h.session.SnapshotOf(ctx, project)
		if err != nil {
			return nil, nil, err
		}
		// SnapshotOf falls back to an arbitrary view. Don't silently use it.
		if v := snapshot.View(); v.Type() != cache.GoPackagesDriverView && v.GoWork() != project && !slices.Contains(v.ModFiles(), project) {
			release()
			return nil, nil, fmt.Errorf("%s is no longer loaded; call a tool with a file or directory in the project to work on", project.Path())
		}
		if err := h.loadNewPackages(ctx, snapshot); err != nil {
			release()
			return nil, nil, err
		}
		return snapshot, release, nil
	}
	views := h.session.Views()
	if len(views) == 0 {
		return nil, nil, fmt.Errorf("No active builds.")
	}
	snapshot, release, err := views[0].Snapshot()
	if err != nil {
		return nil, nil, err
	}
	if err := h.loadNewPackages(ctx, snapshot); err != nil {
		release()
		return nil, nil, err
	}
	return snapshot, release, nil
}

// loadNewPackages calls [Headless.loadNewPackages] in headless mode.
func (h *handler) loadNewPackages(ctx context.Context, snapshot *cache.Snapshot) error {
	if h.headless == nil {
		return nil
	}
	return h.headless.loadNewPackages(ctx, snapshot)
}

// selectProject records that a tool parameter named dir (or a file in it).
// In headless mode, it loads the module or workspace containing dir, and makes
// it the default for later calls that don't name a file. It returns the
// project's go.mod or go.work file, or "" if there is none.
func (h *handler) selectProject(ctx context.Context, dir string) (protocol.DocumentURI, error) {
	if h.headless == nil {
		return "", nil
	}
	uri, err := h.headless.addProject(ctx, h.session, h.lspServer, dir)
	if err != nil {
		return "", err
	}
	if uri != "" {
		h.recent.Store(&uri)
	} else if views := h.session.Views(); len(views) > 0 && views[0].Type() == cache.AdHocView && sameFile(dir, views[0].Root().Path()) {
		// The default view is not in a module. If it has Go code, return to it.
		snapshot, release, err := views[0].Snapshot()
		if err != nil {
			return "", nil // view is shut down
		}
		defer release()
		pkgs, err := snapshot.WorkspaceMetadata(ctx)
		if err != nil {
			return "", err
		}
		if len(pkgs) > 0 {
			h.recent.Store(nil)
		}
	}
	return uri, nil
}

// fileOf is like [cache.Session.FileOf], but does a sanity check for file
// changes. Currently, it checks for modified files in the transitive closure
// of the file's narrowest package.
//
// This helps avoid stale packages, but is not a substitute for real file
// watching, as it misses things like files being added to a package. In
// headless mode, [Headless.refresh] finds those at the start of each tool call.
//
// In headless mode, fileOf also loads the module or workspace containing the
// file, and any new packages, if they aren't loaded yet.
func (h *handler) fileOf(ctx context.Context, filePath string) (file.Handle, *cache.Snapshot, func(), error) {
	uri := protocol.URIFromPath(filePath)
	project, err := h.selectProject(ctx, uri.DirPath())
	if err != nil {
		return nil, nil, nil, err
	}
	if project != "" {
		uri = respell(uri, project.Dir())
	}
	fh, snapshot, release, err := h.session.FileOf(ctx, uri)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := h.loadNewPackages(ctx, snapshot); err != nil {
		release()
		return nil, nil, nil, err
	}
	md, err := snapshot.NarrowestMetadataForFile(ctx, uri)
	if err != nil {
		release()
		return nil, nil, nil, err
	}
	fileEvents, err := checkForFileChanges(ctx, snapshot, md.ID)
	if err != nil {
		release()
		return nil, nil, nil, err
	}
	if len(fileEvents) == 0 {
		return fh, snapshot, release, nil
	}
	release() // snapshot is not latest

	// We detect changed files: process them before getting the snapshot.
	mods := file.EventsToModifications(fileEvents)
	if h.headless != nil {
		err = h.headless.modify(ctx, h.session, mods)
	} else {
		_, err = h.session.DidModifyFiles(ctx, mods)
	}
	if err != nil {
		return nil, nil, nil, err
	}
	fh, snapshot, release, err = h.session.FileOf(ctx, uri)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := h.loadNewPackages(ctx, snapshot); err != nil {
		release()
		return nil, nil, nil, err
	}
	return fh, snapshot, release, nil
}

// respell returns uri in terms of dir if it is below the same directory by
// another name, for example because of a symbolic link. Views compare names.
func respell(uri, dir protocol.DocumentURI) protocol.DocumentURI {
	if dir.Encloses(uri) {
		return uri
	}
	info, err := os.Stat(dir.Path())
	if err != nil {
		return uri
	}
	path := uri.Path()
	for d := filepath.Dir(path); ; d = filepath.Dir(d) {
		if info2, err := os.Stat(d); err == nil && os.SameFile(info, info2) {
			if rel, err := filepath.Rel(d, path); err == nil {
				return protocol.URIFromPath(filepath.Join(dir.Path(), rel))
			}
		}
		if d == filepath.Dir(d) {
			return uri
		}
	}
}

// checkForFileChanges checks for file changes in the transitive closure of
// the given package, by checking file modification time. Since it does not
// actually read file contents, it may miss changes that occur within the mtime
// resolution of the current file system (on some operating systems, this may
// be as much as a second).
//
// It also doesn't catch package changes that occur due to added files or
// changes to the go.mod file.
func checkForFileChanges(ctx context.Context, snapshot *cache.Snapshot, id metadata.PackageID) ([]protocol.FileEvent, error) {
	var events []protocol.FileEvent

	seen := make(set.Set[metadata.PackageID])
	var checkPkg func(id metadata.PackageID) error
	checkPkg = func(id metadata.PackageID) error {
		if !seen.Insert(id) {
			return nil
		}

		mp := snapshot.Metadata(id)
		for _, uri := range mp.CompiledGoFiles {
			fh, err := snapshot.ReadFile(ctx, uri)
			if err != nil {
				return err // context cancelled
			}

			mtime, mtimeErr := fh.ModTime()
			fi, err := os.Stat(uri.Path())
			switch {
			case err != nil:
				if mtimeErr == nil {
					// file existed, and doesn't anymore, so the file was deleted
					events = append(events, protocol.FileEvent{URI: uri, Type: protocol.Deleted})
				}
			case mtimeErr != nil:
				// err == nil (from above), so the file was created
				events = append(events, protocol.FileEvent{URI: uri, Type: protocol.Created})
			case !mtime.IsZero() && fi.ModTime().After(mtime):
				events = append(events, protocol.FileEvent{URI: uri, Type: protocol.Changed})
			}
		}
		for _, depID := range mp.DepsByPkgPath {
			if err := checkPkg(depID); err != nil {
				return err
			}
		}
		return nil
	}
	return events, checkPkg(id)
}

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}
}
