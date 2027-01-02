// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cache

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/gopls/internal/file"
	"golang.org/x/tools/gopls/internal/label"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/util/vetfile"
	"golang.org/x/tools/internal/event"
)

// A ParsedVetFile contains the results of parsing a go.vet file.
type ParsedVetFile struct {
	URI         protocol.DocumentURI
	File        *vetfile.File // nil if ParseErrors is non-empty
	Mapper      *protocol.Mapper
	ParseErrors []*Diagnostic
}

// ParseVet parses a go.vet file, using a cache. It may return partial results and an error.
func (s *Snapshot) ParseVet(ctx context.Context, fh file.Handle) (*ParsedVetFile, error) {
	uri := fh.URI()

	type parseVetKey file.Identity
	type parseVetResult struct {
		parsed *ParsedVetFile
		err    error
	}

	s.mu.Lock()
	entry, hit := s.parseVetPromises.Get(uri)
	if !hit {
		var release func()
		entry, release = s.store.Promise(parseVetKey(fh.Identity()), func(ctx context.Context, _ any) any {
			parsed, err := parseVetImpl(ctx, fh)
			return parseVetResult{parsed, err}
		})
		s.parseVetPromises.Set(uri, entry, func(_, _ any) { release() })
	}
	s.mu.Unlock()

	// Await result.
	v, err := s.awaitPromise(ctx, entry)
	if err != nil {
		return nil, err
	}
	res := v.(parseVetResult)
	return res.parsed, res.err
}

// parseVetImpl parses a go.vet file.
func parseVetImpl(ctx context.Context, fh file.Handle) (*ParsedVetFile, error) {
	_, done := event.Start(ctx, "cache.ParseVet", label.URI.Of(fh.URI()))
	defer done()

	content, err := fh.Content()
	if err != nil {
		return nil, err
	}
	m := protocol.NewMapper(fh.URI(), content)
	vf, parseErr := vetfile.Parse(fh.URI().Path(), content)
	var parseErrors []*Diagnostic
	if parseErr != nil {
		mfErrList, ok := errors.AsType[modfile.ErrorList](parseErr)
		if !ok {
			return nil, fmt.Errorf("unexpected parse error type %T: %v", parseErr, parseErr)
		}
		for _, mfErr := range mfErrList {
			rng, err := m.OffsetRange(mfErr.Pos.Byte, mfErr.Pos.Byte)
			if err != nil {
				return nil, err
			}
			parseErrors = append(parseErrors, &Diagnostic{
				URI:      fh.URI(),
				Range:    rng,
				Severity: protocol.SeverityError,
				Source:   ParseError,
				Message:  mfErr.Err.Error(),
			})
		}
	}
	return &ParsedVetFile{
		URI:         fh.URI(),
		File:        vf,
		Mapper:      m,
		ParseErrors: parseErrors,
	}, parseErr
}
