// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/internal/jsonrpc2"
)

// lsp implements the lsp verb for gopls.
type lsp struct {
	app   *application
	Input string `flag:"input" help:"read raw JSON-RPC messages from file (or - for stdin)"`
}

func (l *lsp) Name() string      { return "lsp" }
func (l *lsp) Parent() string    { return l.app.Name() }
func (l *lsp) Usage() string     { return "[lsp-flags]" }
func (l *lsp) ShortHelp() string { return "send raw LSP JSON-RPC messages to gopls" }

func (l *lsp) DetailedHelp(f *flag.FlagSet) {
	fmt.Fprint(f.Output(), `
The lsp command sends raw LSP JSON-RPC messages (one per line) to gopls
and writes JSON-RPC responses and workspace/applyEdit requests to stdout.
The -input flag is required; blank lines in the input are ignored, and
-input=- flushes each response immediately for streaming callers.

Lifecycle methods (initialize, initialized, shutdown, exit) are managed
automatically by gopls and must not appear in the input. Server-initiated
workspace/applyEdit requests are printed to stdout without modifying files on
disk and are acknowledged automatically; callers must not reply to them.

JSON-RPC error responses from the server are written to stdout and exit 0.
Invalid input lines or transport errors abort immediately and exit non-zero.
Failed notifications log to stderr and exit non-zero after remaining input is
processed (in -remote mode, server-side notification errors are not reported).

Example:

	$ gopls lsp -input=requests.jsonl
	$ printf '{"jsonrpc":"2.0","id":1,"method":"workspace/symbol","params":{"query":"main"}}\n' | gopls lsp -input=-

lsp-flags:
`)
	printFlagDefaults(f)
}

func (l *lsp) Run(ctx context.Context, args ...string) error {
	if len(args) > 0 {
		return commandLineErrorf("lsp does not accept positional arguments")
	}
	if l.Input == "" {
		return commandLineErrorf("lsp requires -input")
	}

	var in io.Reader = os.Stdin
	if l.Input != "-" {
		f, err := os.Open(l.Input)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}

	out := newLSPWriter(os.Stdout)
	// Install the applyEdit handler before connect so the remote client
	// reader goroutine sees it without a race.
	l.app.applyEdit = printApplyEdit(out)

	cli, _, err := l.app.connect(ctx)
	if err != nil {
		return err
	}
	defer cli.terminate(ctx)

	methods := protocol.ServerMethods()
	// Read with bufio.Reader.ReadBytes rather than bufio.Scanner so lines
	// have no 64 KiB cap (textDocument/didOpen messages can be arbitrarily
	// large). Process len(line) > 0 before checking io.EOF to handle a final
	// line without a trailing newline.
	reader := bufio.NewReader(in)
	var lineNum int
	var notifyFailed bool
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return fmt.Errorf("line %d: reading input: %w", lineNum+1, err)
		}
		if len(line) > 0 {
			lineNum++
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				if err := l.handleLine(ctx, cli, out, methods, lineNum, trimmed, &notifyFailed); err != nil {
					return err
				}
			}
		}
		if err == io.EOF {
			break
		}
	}

	// JSON-RPC error responses are emitted as data and still exit 0, but
	// failed notifications are logged to stderr and exit non-zero once the
	// remaining input has been processed.
	if notifyFailed {
		return fmt.Errorf("one or more notifications failed")
	}
	return nil
}

// lspWriter serializes JSONL messages written to its underlying writer.
// json.Encoder.Encode buffers each message and trailing newline into a single
// Write, so interactive stdin drivers receive each response immediately.
type lspWriter struct {
	// mu serializes writes and applyEdit sequence IDs because workspace/applyEdit
	// callbacks can arrive on a separate goroutine (e.g. the client reader
	// goroutine in -remote mode).
	mu  sync.Mutex
	seq int64
	enc *json.Encoder
}

func newLSPWriter(w io.Writer) *lspWriter {
	return &lspWriter{enc: json.NewEncoder(w)}
}

func (lw *lspWriter) writeMessage(msg jsonrpc2.Message) error {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	return lw.enc.Encode(msg)
}

func (lw *lspWriter) writeApplyEdit(p *protocol.ApplyWorkspaceEditParams) error {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	lw.seq++
	id := jsonrpc2.NewStringID(fmt.Sprintf("gopls-lsp:%d", lw.seq))
	req, err := jsonrpc2.NewCall(id, "workspace/applyEdit", p)
	if err != nil {
		return err
	}
	return lw.enc.Encode(req)
}

// printApplyEdit returns a workspace/applyEdit handler that prints each
// request to out as a JSON-RPC line, and reports it applied without
// modifying any files.
func printApplyEdit(out *lspWriter) func(context.Context, *protocol.ApplyWorkspaceEditParams) (*protocol.ApplyWorkspaceEditResult, error) {
	return func(ctx context.Context, p *protocol.ApplyWorkspaceEditParams) (*protocol.ApplyWorkspaceEditResult, error) {
		if err := out.writeApplyEdit(p); err != nil {
			return &protocol.ApplyWorkspaceEditResult{FailureReason: err.Error()}, nil
		}
		return &protocol.ApplyWorkspaceEditResult{Applied: true}, nil
	}
}

// handleLine decodes, validates, and dispatches a single JSONL input message,
// writing any JSON-RPC response to out.
func (l *lsp) handleLine(ctx context.Context, cli *cli, out *lspWriter, methods []protocol.MethodInfo, lineNum int, line []byte, notifyFailed *bool) error {
	msg, err := jsonrpc2.DecodeMessage(line)
	if err != nil {
		return fmt.Errorf("line %d: %w", lineNum, err)
	}

	var req jsonrpc2.Request
	switch m := msg.(type) {
	case *jsonrpc2.Response:
		return fmt.Errorf("line %d: unexpected JSON-RPC response (id %q); callers must not reply to server requests", lineNum, m.ID())
	case jsonrpc2.Request:
		req = m
	default:
		panic(fmt.Sprintf("unexpected jsonrpc2.Message type %T", msg))
	}

	method := req.Method()
	switch method {
	case "initialize", "initialized", "shutdown", "exit":
		return fmt.Errorf("line %d: lifecycle method %q is managed by gopls", lineNum, method)
	}

	idx, ok := slices.BinarySearchFunc(methods, method, func(m protocol.MethodInfo, target string) int {
		return strings.Compare(m.Method, target)
	})
	if !ok {
		return fmt.Errorf("line %d: unknown or non-server method %q", lineNum, method)
	}
	info := methods[idx]

	// Enforce that id presence matches MethodInfo.Notification so in-process
	// and -remote dispatch behave consistently.
	switch r := req.(type) {
	case *jsonrpc2.Call:
		if info.Notification {
			return fmt.Errorf("line %d: method %q is a notification and must not have an id", lineNum, method)
		}
		result, rpcErr, err := cli.callRaw(ctx, method, r.Params())
		if err != nil {
			return fmt.Errorf("line %d: %w", lineNum, err)
		}
		resp, err := jsonrpc2.NewResponse(r.ID(), result, rpcErr)
		if err != nil {
			return fmt.Errorf("line %d: creating response: %w", lineNum, err)
		}
		if err := out.writeMessage(resp); err != nil {
			return fmt.Errorf("line %d: writing response: %w", lineNum, err)
		}

	case *jsonrpc2.Notification:
		if !info.Notification {
			return fmt.Errorf("line %d: method %q is a request and requires an id", lineNum, method)
		}
		// With -remote, only a failure to send is reported; the server
		// does not reply to notifications. Treat transport and cancellation
		// failures as fatal, while in-process handler errors are logged and
		// exit non-zero after remaining input is processed.
		if err := cli.notifyRaw(ctx, method, r.Params()); err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("line %d: %w", lineNum, ctx.Err())
			}
			if cli.conn != nil {
				return fmt.Errorf("line %d: %w", lineNum, err)
			}
			fmt.Fprintf(os.Stderr, "line %d: %v\n", lineNum, err)
			*notifyFailed = true
		}
	default:
		panic(fmt.Sprintf("unexpected jsonrpc2.Request type %T", req))
	}
	return nil
}

// rawParam normalizes an empty or nil json.RawMessage to untyped nil so
// encoding/json marshals it as null instead of failing on empty input.
func rawParam(params json.RawMessage) any {
	if len(params) > 0 {
		return params
	}
	return nil
}

// callRaw invokes method with raw JSON params. In -remote mode (cli.conn != nil),
// it calls protocol.Call so the result passes through verbatim as json.RawMessage
// without decoding into Go types and $/cancelRequest is sent on cancellation.
// Otherwise it dispatches in-process via protocol.ServerDispatchCall and returns
// the Go value for a single marshal by jsonrpc2.NewResponse.
//
// rpcErr is the server's JSON-RPC error response, if any; err reports a
// transport or cancellation failure.
func (cli *cli) callRaw(ctx context.Context, method string, params json.RawMessage) (result any, rpcErr, err error) {
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if cli.conn != nil {
		var raw json.RawMessage
		if err := protocol.Call(ctx, cli.conn, method, rawParam(params), &raw); err != nil {
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			if wireErr, ok := errors.AsType[*jsonrpc2.WireError](err); ok {
				return nil, wireErr, nil
			}
			return nil, nil, err
		}
		return raw, nil, nil
	}
	resp, valid, callErr := protocol.ServerDispatchCall(ctx, cli.server, method, params)
	if !valid {
		return nil, jsonrpc2.ErrMethodNotFound, nil
	}
	if callErr != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, callErr, nil
	}
	return resp, nil, nil
}

// notifyRaw sends notification method with raw JSON params.
func (cli *cli) notifyRaw(ctx context.Context, method string, params json.RawMessage) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if cli.conn != nil {
		return cli.conn.Notify(ctx, method, rawParam(params))
	}
	_, valid, err := protocol.ServerDispatchCall(ctx, cli.server, method, params)
	if !valid {
		return jsonrpc2.ErrMethodNotFound
	}
	return err
}
