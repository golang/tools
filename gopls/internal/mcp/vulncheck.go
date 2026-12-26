// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mcp

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/vulncheck/scan"
	"golang.org/x/tools/internal/collection/set"
)

type vulncheckParams struct {
	Dir     string `json:"dir,omitempty" jsonschema:"directory to run the vulnerability check within"`
	Pattern string `json:"pattern,omitempty" jsonschema:"package pattern to check"`
}

type GroupedVulnFinding struct {
	ID               string   `json:"id"`
	Details          string   `json:"details"`
	AffectedPackages []string `json:"affectedPackages"`
}

type VulncheckResultOutput struct {
	Findings []GroupedVulnFinding `json:"findings,omitempty"`
	Logs     string               `json:"logs,omitempty"`
}

func (h *handler) vulncheckHandler(ctx context.Context, req *mcp.CallToolRequest, params *vulncheckParams) (*mcp.CallToolResult, *VulncheckResultOutput, error) {
	countGoVulncheckMCP.Inc()
	// Resolve the project once, as concurrent calls may select another.
	var project protocol.DocumentURI
	if uri := h.recent.Load(); uri != nil {
		project = *uri
	}
	dir := params.Dir
	if dir != "" {
		dir = parseDirURI(dir).Path()
		var err error
		project, err = h.selectProject(ctx, dir)
		if err != nil {
			return nil, nil, err
		}
	}
	snapshot, release, err := h.snapshotOf(ctx, project)
	if err != nil {
		return nil, nil, err
	}
	defer release()

	if dir == "" {
		dir = snapshot.View().Root().Path()
	}

	pattern := params.Pattern
	if pattern == "" {
		pattern = "./..."
	}

	var logBuf bytes.Buffer
	result, err := scan.RunGovulncheck(ctx, pattern, snapshot, dir, &logBuf)
	if err != nil {
		return nil, nil, fmt.Errorf("running govulncheck failed: %v\nLogs:\n%s", err, logBuf.String())
	}

	groupedPkgs := make(map[string]set.Set[string])
	for _, finding := range result.Findings {
		if osv := result.Entries[finding.OSV]; osv != nil {
			if _, ok := groupedPkgs[osv.ID]; !ok {
				groupedPkgs[osv.ID] = make(set.Set[string])
			}
			pkg := finding.Trace[0].Package
			if pkg == "" {
				pkg = "Go standard library"
			}
			groupedPkgs[osv.ID].Insert(pkg)
		}
	}

	var output VulncheckResultOutput
	if len(groupedPkgs) > 0 {
		output.Findings = make([]GroupedVulnFinding, 0, len(groupedPkgs))
		for id, pkgsSet := range groupedPkgs {
			pkgs := slices.Sorted(maps.Keys(pkgsSet))

			output.Findings = append(output.Findings, GroupedVulnFinding{
				ID:               id,
				Details:          result.Entries[id].Details,
				AffectedPackages: pkgs,
			})
		}
		sort.Slice(output.Findings, func(i, j int) bool {
			return output.Findings[i].ID < output.Findings[j].ID
		})
	}

	if logBuf.Len() > 0 {
		output.Logs = logBuf.String()
	}

	var summary bytes.Buffer
	fmt.Fprintf(&summary, "Vulnerability check for pattern %q complete. Found %d vulnerabilities.", pattern, len(output.Findings))
	if output.Logs != "" {
		fmt.Fprintf(&summary, "\nLogs are available in the structured output.")
	}

	return nil, &output, nil
}
