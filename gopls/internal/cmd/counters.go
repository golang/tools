// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"strings"

	"golang.org/x/telemetry/counter"
)

// Proposed counters for evaluating usage of the Go MCP Server. These counters
// increment when the user starts up the server in attached or headless mode.
var (
	countHeadlessMCPStdIO = counter.New("gopls/mcp-headless:stdio")
	countHeadlessMCPSSE   = counter.New("gopls/mcp-headless:sse")
	countAttachedMCP      = counter.New("gopls/mcp")
)

// countSubcommand records a gopls/subcommand:<name> telemetry counter for leaf
// CLI subcommands (excluding serve). It is called after flag parsing succeeds
// and immediately before Run, so flag-parsing errors, unknown commands, and
// -h/-help invocations are not counted, whereas argument-validation and
// execution errors inside Run are counted.
func countSubcommand(cmd command) {
	if _, ok := cmd.(*serve); ok || len(getSubcommands(cmd)) > 0 {
		return
	}
	bucket := strings.ReplaceAll(strings.TrimPrefix(cmdPath(cmd), "gopls "), " ", "-")
	// Record -input mode separately so it stays distinct from future per-method
	// subcommands (gopls/subcommand:lsp-<method>). Bare 'gopls lsp' without
	// -input is an error, so don't emit an error-only bucket for it.
	if l, ok := cmd.(*lsp); ok {
		if l.Input == "" {
			return
		}
		bucket = "lsp-input"
	}
	counter.Inc("gopls/subcommand:" + bucket)
}
