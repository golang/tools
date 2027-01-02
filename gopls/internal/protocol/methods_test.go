// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package protocol_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/internal/jsonrpc2"
)

// recordingConn is a minimal jsonrpc2.Conn that records the method and
// Call vs Notify kind of each outgoing RPC.
type recordingConn struct {
	jsonrpc2.Conn
	method   string
	isNotify bool
}

func (c *recordingConn) Call(_ context.Context, method string, _, _ any) (jsonrpc2.ID, error) {
	c.method = method
	c.isNotify = false
	return jsonrpc2.NewIntID(1), nil
}

func (c *recordingConn) Notify(_ context.Context, method string, _ any) error {
	c.method = method
	c.isNotify = true
	return nil
}

func TestServerMethods(t *testing.T) {
	methods := protocol.ServerMethods()
	serverType := reflect.TypeFor[protocol.Server]()

	if len(methods) != serverType.NumMethod() {
		t.Fatalf("len(ServerMethods()) = %d, want %d (Server interface methods)", len(methods), serverType.NumMethod())
	}

	ctx := t.Context()
	rec := &recordingConn{}
	dispatcher := protocol.ServerDispatcher(rec)
	dispatcherVal := reflect.ValueOf(dispatcher)

	seen := make(map[string]bool, len(methods))
	for i, info := range methods {
		if i > 0 && info.Method <= methods[i-1].Method {
			t.Errorf("ServerMethods not strictly sorted at index %d: %q <= %q", i, info.Method, methods[i-1].Method)
		}
		if seen[info.Name] {
			t.Errorf("duplicate Go method name %q in ServerMethods", info.Name)
		}
		seen[info.Name] = true

		m, ok := serverType.MethodByName(info.Name)
		if !ok {
			t.Errorf("ServerMethods[%q]: method %q not found on protocol.Server", info.Method, info.Name)
			continue
		}

		// Verify Params matches the method's parameter signature:
		// (context.Context) or (context.Context, *Params).
		args := []reflect.Value{reflect.ValueOf(ctx)}
		if info.Params == nil {
			if m.Type.NumIn() != 1 {
				t.Errorf("%s (%s): Params is nil, but Server.%s takes %d args", info.Method, info.Name, info.Name, m.Type.NumIn())
				continue
			}
		} else {
			wantParam := reflect.PointerTo(info.Params)
			if m.Type.NumIn() != 2 || m.Type.In(1) != wantParam {
				t.Errorf("%s (%s): Params = %v, but Server.%s signature is %v", info.Method, info.Name, info.Params, info.Name, m.Type)
				continue
			}
			args = append(args, reflect.New(info.Params))
		}

		// Cross-check info.Method and info.Notification against ServerDispatcher.
		rec.method = ""
		dispatcherVal.MethodByName(info.Name).Call(args)
		if rec.method != info.Method {
			t.Errorf("ServerDispatcher.%s sent method %q, want %q", info.Name, rec.method, info.Method)
		}
		if rec.isNotify != info.Notification {
			t.Errorf("ServerDispatcher.%s isNotify = %v, want %v", info.Name, rec.isNotify, info.Notification)
		}

		// Verify ServerDispatchCall recognizes info.Method.
		if _, valid, _ := protocol.ServerDispatchCall(ctx, dispatcher, info.Method, json.RawMessage("{}")); !valid {
			t.Errorf("ServerDispatchCall did not recognize method %q", info.Method)
		}

		// Verify Short and Doc hygiene.
		if info.Short == "" {
			t.Errorf("%s (%s): Short description is empty", info.Method, info.Name)
		}
		if strings.ContainsAny(info.Short, "\r\n`") || strings.Contains(info.Short, "{@link") {
			t.Errorf("%s (%s): malformed Short description: %q", info.Method, info.Name, info.Short)
		}
		if info.Doc != "" && !strings.HasPrefix(info.Doc, "https://microsoft.github.io/language-server-protocol/") {
			t.Errorf("%s (%s): unexpected Doc URL: %q", info.Method, info.Name, info.Doc)
		}
	}
}
