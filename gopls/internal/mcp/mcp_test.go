// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mcp_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/tools/gopls/internal/cache"
	"golang.org/x/tools/gopls/internal/file"
	internalmcp "golang.org/x/tools/gopls/internal/mcp"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/settings"
	"golang.org/x/tools/internal/collection/set"
	"golang.org/x/tools/internal/testenv"
)

type emptySessions struct {
}

// FirstSession implements mcp.Sessions.
func (e emptySessions) FirstSession() (*cache.Session, protocol.Server) {
	return nil, nil
}

// Session implements mcp.Sessions.
func (e emptySessions) Session(string) (*cache.Session, protocol.Server) {
	return nil, nil
}

// SetSessionExitFunc implements mcp.Sessions.
func (e emptySessions) SetSessionExitFunc(func(string)) {
}

func TestContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	res := make(chan error)
	go func() {
		res <- internalmcp.Serve(ctx, "localhost:0", emptySessions{}, true, nil)
	}()

	time.Sleep(1 * time.Second)
	cancel()

	select {
	case err := <-res:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("mcp server unexpected return got %v, want: %v", err, http.ErrServerClosed)
		}
	case <-time.After(5 * time.Second):
		t.Errorf("mcp server did not terminate after 5 seconds of context cancellation")
	}
}

func TestClientRootChange(t *testing.T) {
	foundError := make(chan error, 1)
	foundAll := []chan struct{}{
		make(chan struct{}), // after initialized
		make(chan struct{}), // after roots/list_changed
	}

	wantRoots := []set.Set[string]{
		set.Of( // after initialized
			"file:///path/to/one",
			"file:///path/to/two",
		),
		set.Of( // after roots/list_changed
			"file:///path/to/one",
			"file:///path/to/two",
			"file:///path/to/three",
			"file:///path/to/four",
		),
	}

	var callCount int

	server := internalmcp.NewServer(nil, nil, func(res *mcp.ListRootsResult, err error) {
		if err != nil {
			foundError <- err
			return
		}

		if callCount >= len(wantRoots) {
			t.Errorf("Handler called more times than expected: %d", callCount)
			return
		}

		expected := wantRoots[callCount]

		if len(res.Roots) != len(expected) {
			t.Errorf("Phase %d: expected %d roots, got %d", callCount+1, len(expected), len(res.Roots))
			return
		}

		for _, r := range res.Roots {
			if !expected.Contains(r.URI) {
				t.Errorf("Phase %d: unexpected root %s", callCount+1, r)
			}
		}

		callCount++
		close(foundAll[callCount-1]) // Signal that this phase is complete
	})

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client"}, nil)
	client.AddRoots(&mcp.Root{
		Name: "one",
		URI:  "file:///path/to/one",
	}, &mcp.Root{
		Name: "two",
		URI:  "file:///path/to/two",
	})

	clientTransport, serverTransport := mcp.NewInMemoryTransports()

	ctx := t.Context()

	// Connect server and client
	serverSession, _ := server.Connect(ctx, serverTransport, nil)
	defer serverSession.Close()

	// ListRoots is a server-initiated request, so this session negotiates a
	// protocol version (2025-11-25) that supports server-initiated roots (SEP-2577).
	clientSession, _ := client.Connect(ctx, clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	defer clientSession.Close()

	// Phase 1: Wait for the initial handshake and first root fetch
	select {
	case <-foundAll[0]:
		t.Log("Phase 1: Initial roots received successfully.")
	case err := <-foundError:
		t.Fatalf("Server handler error during initialization: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("Timeout waiting for initial roots.")
	}

	// Trigger the root change
	client.AddRoots(&mcp.Root{
		Name: "three",
		URI:  "file:///path/to/three",
	}, &mcp.Root{
		Name: "four",
		URI:  "file:///path/to/four",
	})

	// Phase 2: Wait for the server to catch the notification and fetch the updated roots
	select {
	case <-foundAll[1]:
		t.Log("Phase 2: Updated roots received successfully.")
	case err := <-foundError:
		t.Fatalf("Server handler error after root change: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("Timeout waiting for updated roots.")
	}
}

// TestDiagnosticsAfterModChange verifies that go_diagnostics without files loads
// the workspace if necessary, instead of reporting that there are no diagnostics.
func TestDiagnosticsAfterModChange(t *testing.T) {
	testenv.NeedsExec(t)
	t.Setenv("GOPACKAGESDRIVER", "off")
	t.Setenv("GOWORK", "")

	dir := t.TempDir()
	write := func(name, content string) protocol.DocumentURI {
		t.Helper()
		filename := filepath.Join(dir, name)
		if err := os.WriteFile(filename, []byte(content), 0666); err != nil {
			t.Fatal(err)
		}
		return protocol.URIFromPath(filename)
	}
	write("go.mod", "module example.com/a\ngo 1.18\n")
	write("a.go", "package a\n\nvar _ = undefinedName\n")

	ctx := t.Context()
	session := cache.NewSession(ctx, cache.New(nil))
	defer session.Shutdown(ctx)
	uri := protocol.URIFromPath(dir)
	opts := settings.DefaultOptions()
	env, err := cache.FetchGoEnv(ctx, uri, opts)
	if err != nil {
		t.Fatal(err)
	}
	_, snapshot, release, err := session.NewView(ctx, &cache.Folder{Dir: uri, Options: opts, Env: *env})
	if err != nil {
		t.Fatal(err)
	}
	snapshot.AwaitInitialized(ctx)
	release()

	// Neither change loads the packages.
	for _, uri := range []protocol.DocumentURI{
		write("go.mod", "module example.com/b\ngo 1.18\n"),
		write("a.go", "package a\n\nvar _ = undefinedName // changed\n"),
	} {
		if _, err := session.DidModifyFiles(ctx, []file.Modification{{URI: uri, Action: file.Change, OnDisk: true}}); err != nil {
			t.Fatal(err)
		}
	}

	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := internalmcp.NewServer(session, nil, nil).Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	clientSession, err := mcp.NewClient(&mcp.Implementation{Name: "test-client"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clientSession.Close()

	res, err := clientSession.CallTool(ctx, &mcp.CallToolParams{Name: "go_diagnostics", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Content) != 1 {
		t.Fatalf("go_diagnostics returned %d content items, want 1", len(res.Content))
	}
	if text, ok := res.Content[0].(*mcp.TextContent); !ok || !strings.Contains(text.Text, "undefinedName") {
		t.Errorf("go_diagnostics = %v, want a diagnostic about undefinedName", res.Content[0])
	}
}
