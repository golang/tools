// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/tools/gopls/internal/cache/metadata"
)

type outlineParams struct {
	PackagePaths []string `json:"packagePaths" jsonschema:"the go package paths to describe"`
}

func (h *handler) outlineHandler(ctx context.Context, req *mcp.CallToolRequest, params outlineParams) (*mcp.CallToolResult, any, error) {
	countGoPackageAPIMCP.Inc()
	snapshot, release, err := h.snapshot(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer release()

	// Await initialization to ensure we've at least got an initial package graph.
	md, err := snapshot.LoadMetadataGraph(ctx)
	if err != nil {
		return nil, nil, err
	}
	var content []mcp.Content
	for _, pkgPath := range params.PackagePaths {
		if mp := md.NarrowestForPath(metadata.PackagePath(pkgPath)); mp != nil {
			if summary := summarizePackage(ctx, snapshot, mp); summary != "" {
				content = append(content, &mcp.TextContent{Text: summary})
			}
		}
	}
	return &mcp.CallToolResult{
		Content: content,
	}, nil, nil
}
