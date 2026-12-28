package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"mywhoosh2garmin/internal/syncer"
)

func TestSchedulerRunsImmediatelyAndNeverOverlaps(t *testing.T) {
	var active, maxActive, runs atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{}, 10)

	s := NewScheduler(50*time.Millisecond, func(ctx context.Context) syncer.RunResult {
		n := active.Add(1)
		for {
			m := maxActive.Load()
			if n <= m || maxActive.CompareAndSwap(m, n) {
				break
			}
		}
		runs.Add(1)
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		active.Add(-1)
		return syncer.RunResult{Uploaded: 1}
	})

	ctx, cancel := context.WithCancel(context.Background())
	s.Start(ctx)

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("no immediate first run")
	}

	// While the first run blocks: manual trigger is rejected, the timer
	// does not start a second run.
	if err := s.Trigger(); !errors.Is(err, ErrRunning) {
		t.Fatalf("Trigger during run = %v, want ErrRunning", err)
	}
	if running, _, _ := s.State(); !running {
		t.Fatal("State must report running")
	}
	time.Sleep(150 * time.Millisecond)
	if runs.Load() != 1 {
		t.Fatalf("runs = %d during blocked run, want 1", runs.Load())
	}

	close(release) // let all further runs finish immediately
	time.Sleep(200 * time.Millisecond)

	if runs.Load() < 2 {
		t.Fatalf("interval did not trigger further runs (runs=%d)", runs.Load())
	}
	if maxActive.Load() != 1 {
		t.Fatalf("max concurrent runs = %d, want 1", maxActive.Load())
	}
	_, last, next := s.State()
	if last == nil || last.Uploaded != 1 || next.IsZero() {
		t.Fatalf("last=%v next=%v", last, next)
	}

	cancel()
	done := make(chan struct{})
	go func() { s.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("scheduler did not stop after cancel")
	}
	if err := s.Trigger(); err == nil {
		t.Fatal("Trigger after stop must fail")
	}
}

func TestSchedulerManualTrigger(t *testing.T) {
	var runs atomic.Int32
	s := NewScheduler(time.Hour, func(context.Context) syncer.RunResult {
		runs.Add(1)
		return syncer.RunResult{}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	waitFor(t, func() bool { r, _, _ := s.State(); return runs.Load() == 1 && !r })

	if err := s.Trigger(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return runs.Load() == 2 })
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
