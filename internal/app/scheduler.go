package app

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// Scheduler runs background work in-process (spec §5). main ticks RunDue
// every 30s; tests call RunDue directly after moving the fake clock.
type Scheduler struct {
	runMu sync.Mutex // keeps scheduler passes in order
	now   func() time.Time
	log   *slog.Logger
	mu    sync.Mutex
	jobs  []*job
}

type job struct {
	mu        sync.Mutex // guards due, run and failure tracking
	name      string
	component string
	failures  int
	due       func(now time.Time) bool
	run       func(ctx context.Context, now time.Time) error
}

// Add registers a job. due is asked on every RunDue; run happens when it says yes.
func (s *Scheduler) Add(name string, due func(time.Time) bool, run func(context.Context, time.Time) error) {
	s.add("scheduler", name, due, run)
}

func (s *Scheduler) add(component, name string, due func(time.Time) bool, run func(context.Context, time.Time) error) *job {
	j := &job{component: component, name: name, due: due, run: run}
	s.mu.Lock()
	s.jobs = append(s.jobs, j)
	s.mu.Unlock()
	return j
}

// RunDue runs every due job once, in registration order. A failing or
// panicking job is logged and never stops the others.
func (s *Scheduler) RunDue(ctx context.Context) {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	s.mu.Lock()
	jobs := append([]*job(nil), s.jobs...)
	s.mu.Unlock()
	now := s.now()
	for _, j := range jobs {
		s.runObserved(ctx, j, now, false)
	}
}

// runObserved tracks scheduled and on-demand runs of the same job together.
func (s *Scheduler) runObserved(ctx context.Context, j *job, now time.Time, force bool) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !force && !j.due(now) {
		return nil
	}
	started := time.Now()
	err := runJob(ctx, j, now)
	if err != nil {
		j.failures++
		s.log.WarnContext(ctx, "scheduled job failed", "component", j.component, "job", j.name,
			"error", logError(err), "will_retry", true, "consecutive_failures", j.failures, "duration_ms", time.Since(started).Milliseconds())
	} else if j.failures > 0 {
		s.log.InfoContext(ctx, "scheduled job recovered", "component", j.component, "job", j.name, "previous_failures", j.failures)
		j.failures = 0
	}
	return err
}

var errJobPanic = errors.New("job panicked")

func runJob(ctx context.Context, j *job, now time.Time) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = errJobPanic
		}
	}()
	return j.run(ctx, now)
}

// Run ticks RunDue every interval until ctx is done.
func (s *Scheduler) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.RunDue(ctx)
		}
	}
}
