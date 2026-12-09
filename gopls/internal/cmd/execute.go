// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"slices"

	"golang.org/x/tools/gopls/internal/filecache"
	"golang.org/x/tools/gopls/internal/protocol"
	protocolcommand "golang.org/x/tools/gopls/internal/protocol/command"
	"golang.org/x/tools/gopls/internal/util/bug"
)

// execute implements the LSP ExecuteCommand verb for gopls.
type execute struct {
	EditFlags
	app *application
}

func (e *execute) Name() string      { return "execute" }
func (e *execute) Parent() string    { return e.app.Name() }
func (e *execute) Usage() string     { return "[flags] command argument..." }
func (e *execute) ShortHelp() string { return "Execute a gopls custom LSP command" }
func (e *execute) DetailedHelp(f *flag.FlagSet) {
	fmt.Fprint(f.Output(), `
The execute command sends an LSP ExecuteCommand request to gopls,
with a set of optional JSON argument values.
Some commands return a result, also JSON.

Gopls' command set is defined by the command.Interface type; see
https://pkg.go.dev/golang.org/x/tools/gopls/internal/protocol/command#Interface.
It is not a stable interface: commands may change or disappear without notice.

Examples:

	$ gopls execute gopls.add_import '{"ImportPath": "fmt", "URI": "file:///hello.go"}'
	$ gopls execute gopls.run_tests '{"URI": "file:///a_test.go", "Tests": ["Test"]}'
	$ gopls execute gopls.list_known_packages '{"URI": "file:///hello.go"}'

execute-flags:
`)

	printFlagDefaults(f)
}

func (e *execute) Run(ctx context.Context, args ...string) error {
	// This undocumented environment variable allows
	// the cmd integration test (and maintainers) to
	// trigger a call to bug.Report.
	if msg := os.Getenv("TEST_GOPLS_BUG"); msg != "" {
		filecache.Start() // register bug handler
		bug.Report(msg)
		return nil
	}

	if len(args) == 0 {
		return commandLineErrorf("execute requires a command name")
	}
	cmd := args[0]
	if !slices.Contains(protocolcommand.Commands, protocolcommand.Command(cmd)) {
		return commandLineErrorf("unrecognized command: %s", cmd)
	}

	// A command may have multiple arguments, though the only one
	// that currently does so is the "legacy" gopls.test,
	// so we don't show an example of it.
	var jsonArgs []json.RawMessage
	for i, arg := range args[1:] {
		var dummy any
		if err := json.Unmarshal([]byte(arg), &dummy); err != nil {
			return fmt.Errorf("argument %d is not valid JSON: %v", i+1, err)
		}
		jsonArgs = append(jsonArgs, json.RawMessage(arg))
	}

	e.app.editFlags = &e.EditFlags // in case command performs an edit

	cli, _, err := e.app.connect(ctx)
	if err != nil {
		return err
	}
	defer cli.terminate(ctx)

	// The result type depends on the command, so print its JSON as is.
	res, err := executeCommandResult[json.RawMessage](ctx, cli.server, &protocol.Command{
		Command:   cmd,
		Arguments: jsonArgs,
	})
	if err != nil {
		return err
	}
	if string(res) != "null" {
		data, err := json.MarshalIndent(res, "", "\t")
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%s\n", data)
	}
	return nil
}

// executeCommand executes a protocol.Command, ignoring its result.
// Use [executeCommandResult] for commands whose result is needed.
func executeCommand(ctx context.Context, server protocol.Server, cmd *protocol.Command) error {
	_, err := server.ExecuteCommand(ctx, &protocol.ExecuteCommandParams{
		Command:   cmd.Command,
		Arguments: cmd.Arguments,
	})
	return err
}

// executeCommandResult executes a protocol.Command and returns its
// result as a value of type T.
//
// The result of [protocol.Server.ExecuteCommand] has static type any,
// so it is converted to T using [convertJSON].
func executeCommandResult[T any](ctx context.Context, server protocol.Server, cmd *protocol.Command) (T, error) {
	res, err := server.ExecuteCommand(ctx, &protocol.ExecuteCommandParams{
		Command:   cmd.Command,
		Arguments: cmd.Arguments,
	})
	if err != nil {
		var zero T
		return zero, err
	}
	result, err := convertJSON[T](res)
	if err != nil {
		return result, fmt.Errorf("result of %s: %v", cmd.Command, err)
	}
	return result, nil
}

// convertJSON converts v to type T by encoding it as JSON and decoding
// the result.
//
// It is needed for protocol values of static type any (such as command
// results and some server capabilities), whose dynamic type depends on
// how the server is connected: an in-process server provides the
// server's Go value, but a remote server (-remote) provides the generic
// decoding of its JSON form (such as map[string]any). The conversion
// is applied even in-process, so that both modes behave alike.
func convertJSON[T any](v any) (T, error) {
	var result T
	data, err := json.Marshal(v)
	if err != nil {
		return result, fmt.Errorf("encoding %T: %v", v, err)
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return result, fmt.Errorf("decoding as %T: %v", result, err)
	}
	return result, nil
}
