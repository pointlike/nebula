package engine

import (
	"context"
	"runtime"
	"slices"
	"sync"
	"time"

	"nebula/internal/scheduler"
)

// Workers share one FIFO across dispatches. They can keep claiming work while
// the owner is writing history or running orchestration. Bind the step name
// and handler on submission so workers never read the owner's evolving trace.
type job struct {
	lease *scheduler.Lease
	Command
	name     string
	handler  Handler
	release  func()
	deadline int64
}

type workers struct {
	run     Run
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	session *scheduler.Session
	grants  <-chan struct{}
	offers  chan proposal

	mu     sync.Mutex
	active int
	ready  []job
	done   []Result
	wake   chan struct{}
}

func newWorkers(ctx context.Context, run Run) *workers {
	if run.Parallelism <= 0 {
		run.Parallelism = max(2, runtime.GOMAXPROCS(0))
	}
	ctx, cancel := context.WithCancel(ctx)
	return &workers{run: run, ctx: ctx, cancel: cancel, wake: make(chan struct{}, 1)}
}

func (w *workers) submit(commands []Command, nodes []Node) {
	if len(commands) == 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ready = slices.Grow(w.ready, len(commands))
	w.done = slices.Grow(w.done, len(commands))
	for _, cmd := range commands {
		n := &nodes[cmd.ID-1]
		w.ready = append(w.ready, job{Command: cmd, name: n.Name, handler: w.run.handler(n)})
	}
	w.start(len(commands))
}

func (w *workers) start(count int) {
	for range min(count, w.run.Parallelism-w.active) {
		w.active++
		w.wg.Go(w.worker)
	}
}

func (w *workers) worker() {
	w.mu.Lock()
	for len(w.ready) != 0 && w.ctx.Err() == nil {
		j := w.ready[0]
		w.ready[0] = job{}
		w.ready = w.ready[1:]
		w.mu.Unlock()

		ctx := w.ctx
		var stop context.CancelFunc
		if j.lease != nil {
			ctx, stop = j.lease.Running(ctx)
		}
		var cancel context.CancelFunc
		if j.deadline != 0 {
			ctx, cancel = WithAttemptDeadline(ctx, time.UnixMicro(j.deadline))
		}
		result := w.run.work(ctx, j.Command, j.name, j.handler)
		if cancel != nil {
			cancel()
		}
		if stop != nil {
			// Cancellation alone is not proof of termination. In particular
			// a lost remote connection returns indeterminate, never preempted.
			if context.Cause(ctx) == scheduler.ErrPreempted && result.Failure != nil && result.Failure.Kind == "canceled" {
				result.Error = scheduler.ErrPreempted.Error()
				result.Failure = &Failure{Kind: "preempted"}
			}
			stop()
		}
		if j.release != nil {
			j.release()
		}

		w.mu.Lock()
		w.done = append(w.done, result)
		if len(w.done) == 1 {
			// Only the empty-to-nonempty transition sends a wakeup.
			w.wake <- struct{}{}
		}
	}
	w.active--
	w.mu.Unlock()
}

// Wake on the first result and take everything available, in enqueue order.
// No batching delay, even when a sibling is blocked indefinitely.
func (s *execution) take(ctx context.Context, deadline int64) ([]Result, error) {
	w := s.pool
	var alarm <-chan time.Time
	if deadline != 0 {
		timer := time.NewTimer(time.Until(time.UnixMicro(deadline)))
		defer timer.Stop()
		alarm = timer.C
	}
	select {
	case <-alarm:
		return nil, nil
	case <-s.run.ChildrenReady:
		s.pollAt = 0
		return nil, nil
	case <-w.ctx.Done():
		return nil, nil
	case <-w.grants:
		return nil, s.propose(ctx)
	case p := <-w.offers:
		batch := []proposal{p}
		for {
			select {
			case p := <-w.offers:
				batch = append(batch, p)
			default:
				return nil, s.authorize(ctx, batch)
			}
		}
	case <-w.wake:
		w.mu.Lock()
		results := w.done
		w.done = nil
		w.mu.Unlock()
		return results, nil
	}
}

func (w *workers) stop() {
	w.cancel()
	if w.session != nil {
		w.session.Close()
	}
	w.wg.Wait()
	for i, j := range w.ready {
		if j.release != nil {
			j.release()
			w.ready[i].release = nil
		}
	}
}

func (w *workers) drain() []Result {
	if w == nil {
		return nil
	}
	w.stop()
	results := slices.Grow(w.done, len(w.ready))
	for _, j := range w.ready {
		results = append(results, notStarted(j.ID, w.ctx.Err()))
	}
	return results
}
