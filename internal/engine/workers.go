package engine

import (
	"context"
	"runtime"
	"slices"
	"sync"
	"time"
)

// Workers share one FIFO across dispatches. They can keep claiming work while
// the owner is writing history or running orchestration. Bind the handler on
// submission so workers never read the owner's evolving trace.
type job struct {
	Command
	handler Handler
}

type workers struct {
	run    Run
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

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
		w.ready = append(w.ready, job{cmd, w.run.handler(&nodes[cmd.ID-1])})
	}
	for range min(len(commands), w.run.Parallelism-w.active) {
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

		result := w.run.work(w.ctx, j.Command, j.handler)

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
func (w *workers) take(deadline int64) []Result {
	var alarm <-chan time.Time
	if deadline != 0 {
		timer := time.NewTimer(time.Until(time.UnixMicro(deadline)))
		defer timer.Stop()
		alarm = timer.C
	}
	select {
	case <-alarm:
		return nil
	case <-w.ctx.Done():
		return nil
	case <-w.wake:
		w.mu.Lock()
		results := w.done
		w.done = nil
		w.mu.Unlock()
		return results
	}
}

func (w *workers) stop() {
	w.cancel()
	w.wg.Wait()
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
