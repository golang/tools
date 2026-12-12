// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cache

import "testing"

func (t *refreshTimer) scheduled() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.timer != nil
}

// TestModcacheStateRefresh checks that reading the module cache index
// schedules a later refresh, and that a stopped state is not rescheduled
// (golang/go#83963).
func TestModcacheStateRefresh(t *testing.T) {
	s := newModcacheState(t.TempDir())
	defer s.stopTimer()

	s.getIndex() // the index may not exist yet; only the refresh matters
	if !s.refreshTimer.scheduled() {
		t.Fatal("getIndex did not schedule a refresh of the index")
	}

	s.stopTimer()
	if s.refreshTimer.scheduled() {
		t.Fatal("stopTimer did not cancel the scheduled refresh")
	}
	s.getIndex()
	if s.refreshTimer.scheduled() {
		t.Fatal("getIndex scheduled a refresh after stopTimer")
	}
}

// TestRefreshTimerStopBeforeSchedule checks that stopping a timer that has
// no refresh pending prevents later refreshes.
func TestRefreshTimerStopBeforeSchedule(t *testing.T) {
	timer := newRefreshTimer(func() { t.Error("refresh ran after stop") })
	timer.stop()
	timer.schedule()
	if timer.scheduled() {
		t.Fatal("schedule after stop scheduled a refresh")
	}
}
