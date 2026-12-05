// Copyright 2022 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package bench

import (
	"testing"

	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/protocol/command"
	. "golang.org/x/tools/gopls/internal/test/integration"
	"golang.org/x/tools/gopls/internal/test/integration/fake"
)

// BenchmarkInitialWorkspaceLoad benchmarks the initial workspace load time for
// a new editing session.
//
// The OpenFiles variant of this test is more realistic: who cares if gopls is
// initialized if you can't use it? However, this test is left as is to
// preserve the validity of historical data, and to represent the baseline
// performance of validating the workspace state.
func BenchmarkInitialWorkspaceLoad(b *testing.B) {
	repoNames := []string{
		"google-cloud-go",
		"istio",
		"kubernetes",
		"kuma",
		"oracle",
		"pkgsite",
		"starlark",
		"tools",
		"hashiform",
	}
	for _, repoName := range repoNames {
		b.Run(repoName, func(b *testing.B) {
			repo := getRepo(b, repoName)
			// get the (initialized) shared env to ensure the cache is warm.
			// Reuse its GOPATH so that we get cache hits for things in the module
			// cache.
			sharedEnv := repo.sharedEnv(b)
			sharedEnv.AfterChange()
			b.ResetTimer()

			for b.Loop() {
				doIWL(b, sharedEnv.Sandbox.GOPATH(), repo, nil, true)
			}
		})
	}
}

// BenchmarkInitialWorkspaceLoadOpenFiles benchmarks the initial workspace load
// after opening one or more files.
//
// It may differ significantly from [BenchmarkInitialWorkspaceLoad], since
// there is various active state that is proportional to the number of open
// files.
func BenchmarkInitialWorkspaceLoadOpenFiles(b *testing.B) {
	for _, t := range didChangeTests {
		b.Run(t.repo, func(b *testing.B) {
			repo := getRepo(b, t.repo)
			sharedEnv := repo.sharedEnv(b)
			sharedEnv.AfterChange()
			// Warm the cache for the open file (which may create a new view,
			// as in kubernetes.types, and runs open-file analysis).
			doIWL(b, sharedEnv.Sandbox.GOPATH(), repo, []string{t.file}, false)
			b.ResetTimer()

			for b.Loop() {
				doIWL(b, sharedEnv.Sandbox.GOPATH(), repo, []string{t.file}, true)
			}
		})
	}
}

// doIWL runs an initial workspace load and opens any requested files.
// If record is true, it is a timed benchmark iteration: setup, teardown, and
// memory-stat collection are excluded from the benchmark timer, CPU profiling
// is enabled, and memory metrics are reported. When record is false, doIWL is
// used only to warm caches before b.ResetTimer.
func doIWL(b *testing.B, gopath string, repo *repo, openfiles []string, record bool) {
	// Exclude the time to set up the env from the benchmark time, as this may
	// involve installing gopls and/or checking out the repo dir.
	if record {
		b.StopTimer()
	}
	config := fake.EditorConfig{Env: map[string]string{
		"GOPATH":     gopath,
		"GOMODCACHE": modCacheFor(gopath),
	}}
	env, close := repo.newEnv(b, config, "iwl", record)
	if record {
		// Exclude teardown (subprocess shutdown and sandbox cleanup) from the
		// benchmark time, then restart the timer so it is running when doIWL
		// returns to the benchmark loop.
		defer func() {
			b.StopTimer()
			close()
			b.StartTimer()
		}()
		b.StartTimer()
	} else {
		defer close()
	}

	// TODO(rfindley): not awaiting the IWL here leads to much more volatile
	// results. Investigate.
	env.Await(InitialWorkspaceLoad)

	for _, f := range openfiles {
		env.OpenFile(f)
	}

	env.AfterChange()

	if record && env.Editor.HasCommand(command.MemStats) {
		b.StopTimer()
		params := &protocol.ExecuteCommandParams{
			Command: command.MemStats.String(),
		}
		var memstats command.MemStatsResult
		env.ExecuteCommand(params, &memstats)
		b.ReportMetric(float64(memstats.HeapAlloc), "alloc_bytes")
		b.ReportMetric(float64(memstats.HeapInUse), "in_use_bytes")
		b.ReportMetric(float64(memstats.TotalAlloc), "total_alloc_bytes")
		b.StartTimer()
	}
}
