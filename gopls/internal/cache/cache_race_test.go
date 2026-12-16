// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cache

import (
	"context"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	cachelabel "golang.org/x/tools/gopls/internal/label"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/settings"
	"golang.org/x/tools/gopls/internal/vulncheck"
	"golang.org/x/tools/internal/event"
	"golang.org/x/tools/internal/event/core"
	"golang.org/x/tools/internal/event/keys"
	"golang.org/x/tools/internal/event/label"
	"golang.org/x/tools/internal/imports"
	"golang.org/x/tools/internal/testenv"
)

func TestSnapshotModMemoizationConcurrent(t *testing.T) {
	testenv.NeedsTool(t, "go")
	t.Setenv("GOPACKAGESDRIVER", "off")

	files := map[string]string{
		"go.work":  "go 1.21\nuse ./a\n",
		"a/go.mod": "module example.com/a\ngo 1.21\nrequire example.com/b v0.0.0\nreplace example.com/b => ../b\n",
		"a/go.vet": "enable . example.com/b.X\n",
		"a/a.go":   "package a\nimport _ \"example.com/b\"\n",
		"b/go.mod": "module example.com/b\ngo 1.21\n",
		"b/b.go":   "package b\n",
	}
	dir := writeFiles(t, files)
	toURI := func(name string) protocol.DocumentURI {
		return protocol.URIFromPath(filepath.Join(dir, name))
	}

	ctx := t.Context()
	session := NewSession(ctx, New(nil))
	defer session.Shutdown(ctx)

	opts := settings.DefaultOptions()
	opts.Env = map[string]string{GoVersionForVulnTest: "invalid"}
	env, err := FetchGoEnv(ctx, toURI("a"), opts)
	if err != nil {
		t.Fatal(err)
	}
	folder := &Folder{Dir: toURI("a"), Name: "a", Options: opts, Env: *env}
	_, snapshot, release, err := session.NewView(ctx, folder)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	modFH, err := snapshot.ReadFile(ctx, toURI("a/go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	workFH, err := snapshot.ReadFile(ctx, toURI("go.work"))
	if err != nil {
		t.Fatal(err)
	}
	vetFH, err := snapshot.ReadFile(ctx, toURI("a/go.vet"))
	if err != nil {
		t.Fatal(err)
	}

	const goroutines = 8
	mods := make([]*ParsedModule, goroutines)
	works := make([]*ParsedWorkFile, goroutines)
	vets := make([]*ParsedVetFile, goroutines)
	whys := make([]map[string]string, goroutines)
	tidies := make([]*TidiedModule, goroutines)
	vulns := make([]*vulncheck.Result, goroutines)

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Go(func() {
			<-start
			pm, err := snapshot.ParseMod(ctx, modFH)
			if err != nil {
				t.Errorf("ParseMod failed: %v", err)
				return
			}
			mods[i] = pm

			pw, err := snapshot.ParseWork(ctx, workFH)
			if err != nil {
				t.Errorf("ParseWork failed: %v", err)
			}
			works[i] = pw

			pv, err := snapshot.ParseVet(ctx, vetFH)
			if err != nil {
				t.Errorf("ParseVet failed: %v", err)
			}
			vets[i] = pv

			why, err := snapshot.ModWhy(ctx, modFH)
			if err != nil {
				t.Errorf("ModWhy failed: %v", err)
			}
			whys[i] = why

			tidy, err := snapshot.ModTidy(ctx, pm)
			if err != nil {
				t.Errorf("ModTidy failed: %v", err)
			}
			tidies[i] = tidy

			vuln, err := snapshot.ModVuln(ctx, modFH.URI())
			if err != nil {
				t.Errorf("ModVuln failed: %v", err)
			}
			vulns[i] = vuln
		})
	}
	close(start)
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}

	why0 := reflect.ValueOf(whys[0]).Pointer()
	for i := 1; i < goroutines; i++ {
		if mods[i] == nil || mods[i] != mods[0] {
			t.Errorf("ParseMod[%d] = %p, want non-nil %p", i, mods[i], mods[0])
		}
		if works[i] == nil || works[i] != works[0] {
			t.Errorf("ParseWork[%d] = %p, want non-nil %p", i, works[i], works[0])
		}
		if vets[i] == nil || vets[i] != vets[0] {
			t.Errorf("ParseVet[%d] = %p, want non-nil %p", i, vets[i], vets[0])
		}
		if got := reflect.ValueOf(whys[i]).Pointer(); got == 0 || got != why0 {
			t.Errorf("ModWhy[%d] map ptr = %#x, want non-zero %#x", i, got, why0)
		}
		if tidies[i] == nil || tidies[i] != tidies[0] {
			t.Errorf("ModTidy[%d] = %p, want non-nil %p", i, tidies[i], tidies[0])
		}
		if vulns[i] == nil || vulns[i] != vulns[0] {
			t.Errorf("ModVuln[%d] = %p, want non-nil %p", i, vulns[i], vulns[0])
		}
	}
}

func TestSharedModCacheRefreshDirUpdatesRefreshFunc(t *testing.T) {
	// Verify stop() clears refreshFn even when no timer is scheduled (t.timer == nil).
	unscheduled := newRefreshTimer(func() {})
	unscheduled.stop()
	if unscheduled.refreshFn != nil {
		t.Fatal("expected stop() on unscheduled refreshTimer to clear refreshFn")
	}

	dir := t.TempDir()
	c := &sharedModCache{
		caches: make(map[string]*imports.DirInfoCache),
		timers: make(map[string]*refreshTimer),
	}

	var (
		spanMu     sync.Mutex
		sawStart   bool
		spanCtxErr error
	)
	event.SetExporter(func(ctx context.Context, ev core.Event, _ label.Map) context.Context {
		if event.IsStart(ev) &&
			keys.Start.Get(ev) == "cache.sharedModCache.refreshDir" &&
			cachelabel.Directory.Get(ev) == dir {
			spanMu.Lock()
			sawStart = true
			spanCtxErr = ctx.Err()
			spanMu.Unlock()
		}
		return ctx
	})
	defer event.SetExporter(nil)

	var log1Calls, log2Calls atomic.Int32
	log1 := func(string, ...any) { log1Calls.Add(1) }
	log2 := func(string, ...any) { log2Calls.Add(1) }

	ctx1, cancel1 := context.WithCancel(t.Context())
	ctx2, cancel2 := context.WithCancel(t.Context())
	c.refreshDir(ctx1, dir, log1)
	c.refreshDir(ctx2, dir, log2)
	cancel1()
	cancel2()

	c.mu.Lock()
	timer := c.timers[dir]
	c.mu.Unlock()
	if timer == nil {
		t.Fatal("expected refreshTimer to be registered")
	}

	timer.mu.Lock()
	fn := timer.refreshFn
	timer.mu.Unlock()
	timer.stop()
	timer.mu.Lock()
	cleared := timer.refreshFn == nil
	timer.mu.Unlock()
	if !cleared {
		t.Fatal("expected stop() to clear refreshFn")
	}

	fn()
	if log1Calls.Load() != 0 || log2Calls.Load() == 0 {
		t.Fatalf("logger calls: log1=%d, log2=%d; want log1=0, log2>0", log1Calls.Load(), log2Calls.Load())
	}
	spanMu.Lock()
	gotStart, gotErr := sawStart, spanCtxErr
	spanMu.Unlock()
	if !gotStart {
		t.Fatal("did not observe cache.sharedModCache.refreshDir start event")
	}
	if gotErr != nil {
		t.Fatalf("refresh span context err = %v, want nil (context.WithoutCancel)", gotErr)
	}
}
