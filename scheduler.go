package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"mywhoosh2garmin/internal/syncer"
)

// ErrRunning is returned by Trigger while a run is active.
var ErrRunning = errors.New("es läuft bereits ein Sync")

// Scheduler runs sync passes immediately on start, then every interval,
// plus on demand. At most one run is active at a time.
type Scheduler struct {
	run      func(context.Context) syncer.RunResult
	interval time.Duration

	running  atomic.Bool
	finished chan struct{}
	wg       sync.WaitGroup
	ctx      context.Context

	mu   sync.Mutex
	last *syncer.RunResult
	next time.Time
}

// NewScheduler creates a scheduler; call Start to begin.
func NewScheduler(interval time.Duration, run func(context.Context) syncer.RunResult) *Scheduler {
	return &Scheduler{run: run, interval: interval, finished: make(chan struct{}, 1)}
}

// Start runs the scheduling loop until ctx ends. It returns at once.
func (s *Scheduler) Start(ctx context.Context) {
	s.ctx = ctx
	s.mu.Lock()
	s.next = time.Now()
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		timer := time.NewTimer(0) // first run right away
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				s.tryRun() // if a manual run is active, its end re-arms the timer
			case <-s.finished:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(s.interval)
			}
		}
	}()
}

// Wait blocks until the loop and any active run have ended.
func (s *Scheduler) Wait() { s.wg.Wait() }

// Trigger starts a run now, or returns ErrRunning.
func (s *Scheduler) Trigger() error {
	if s.ctx == nil || s.ctx.Err() != nil {
		return errors.New("Scheduler läuft nicht")
	}
	if !s.tryRun() {
		return ErrRunning
	}
	return nil
}

func (s *Scheduler) tryRun() bool {
	if !s.running.CompareAndSwap(false, true) {
		return false
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		r := s.run(s.ctx)
		s.mu.Lock()
		s.last = &r
		s.next = time.Now().Add(s.interval)
		s.mu.Unlock()
		s.running.Store(false)
		select {
		case s.finished <- struct{}{}:
		default:
		}
	}()
	return true
}

// State returns whether a run is active, the last result and the next run.
func (s *Scheduler) State() (running bool, last *syncer.RunResult, next time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running.Load(), s.last, s.next
}
