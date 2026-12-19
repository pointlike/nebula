package runs

import (
	"context"
	"sync"
	"time"

	"nebula/internal/engine"
)

// Record starts a monitor only after the first successful new commit. Pure
// replay and competing writers never publish progress or handle cancellation.
func (s Service) Record(ctx context.Context, run *engine.Run) (context.Context, func() error) {
	ctx, flush, _ := s.RecordLive(ctx, run)
	return ctx, flush
}

// RecordLive also exposes the latest attempt observations for local reads
// between heartbeat flushes. No additional journal writes are needed.
func (s Service) RecordLive(ctx context.Context, run *engine.Run) (context.Context, func() error, *LiveProgress) {
	ctx, cancel := context.WithCancel(ctx)
	r := &recorder{
		Store: s.Store, id: run.ID, cancel: cancel, stop: make(chan struct{}),
		progress: make(map[engine.ID]Progress),
	}
	run.History, run.Observe = r, r.observe
	run.Source, _ = s.Store.(engine.RerunReader)
	// Recording and exporter wrappers decorate journal writes, not inbox
	// reads. Keep the optional reader attached across those layers.
	if run.Signals == nil {
		run.Signals, _ = s.Store.(engine.SignalReader)
	}
	flush := func() error {
		close(r.stop)
		r.wg.Wait()
		cancel()
		return r.err
	}
	return ctx, flush, &LiveProgress{r}
}

// LiveProgress only exposes copies. A fleet projection needs one physical
// attempt, not a snapshot of every open pipeline in a run.
type LiveProgress struct{ r *recorder }

func (p *LiveProgress) Snapshot() []Progress {
	p.r.mu.Lock()
	defer p.r.mu.Unlock()
	return p.r.snapshot()
}

func (p *LiveProgress) Attempt(id engine.ID, attempt int) (engine.Progress, int64) {
	if p != nil && p.r.mu.TryLock() {
		defer p.r.mu.Unlock()
		if v := p.r.progress[id]; v.Attempt == attempt && v.Status == "running" && v.Sample != nil {
			return *v.Sample, v.StartedAt
		}
	}
	return engine.Progress{}, 0
}

type recorder struct {
	Store
	id       string
	cancel   context.CancelFunc
	stop     chan struct{}
	wg       sync.WaitGroup
	started  bool
	err      error
	lastBeat time.Time

	mu       sync.Mutex
	changed  bool
	progress map[engine.ID]Progress
	logs     []Log
	bytes    int
	entries  int
}

// A child has its own journal, progress IDs, cancellation and log buffer.
// Only the underlying store can be shared with another execution.
func (r *recorder) ChildStore() engine.History { return r.Store }

func (r *recorder) RecordChild(ctx context.Context, run *engine.Run) (context.Context, func() error) {
	return (Service{Store: r.Store}).Record(ctx, run)
}

func (r *recorder) Append(ctx context.Context, id string, version int, e engine.Event) error {
	if err := r.Store.Append(ctx, id, version, e); err != nil {
		return err
	}
	if !r.started {
		r.started = true
		r.wg.Go(r.monitor)
	}
	if e.Kind == engine.Finished || e.Kind == engine.Canceled || e.Kind == engine.Waiting {
		r.mu.Lock()
		clear(r.progress)
		r.mu.Unlock()
	} else if len(e.Results) != 0 || len(e.Settled) != 0 {
		r.mu.Lock()
		before := len(r.progress)
		for _, result := range e.Results {
			delete(r.progress, result.Invocation)
		}
		for _, settled := range e.Settled {
			delete(r.progress, settled.ID)
		}
		r.changed = r.changed || len(r.progress) != before
		r.mu.Unlock()
	}
	return nil
}

func (r *recorder) observe(o engine.Observation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if o.Progress.Total != 0 {
		p := r.progress[o.ID]
		if o.Attempt == 0 {
			p.ID, p.Status = o.ID, "pending"
		} else if p.Attempt != o.Attempt || p.Status != "running" {
			return // late report after completion, cancellation or retry
		}
		if p.Sample == nil {
			p.Sample = new(engine.Progress)
			r.progress[o.ID] = p
		} else if p.Sample.At > o.Progress.At {
			return
		}
		*p.Sample = o.Progress
		r.changed = true
		return
	}
	if o.Status != "" {
		p := r.progress[o.ID]
		p.ID, p.Status, p.Attempt = o.ID, o.Status, o.Attempt
		p.Sample = nil
		if o.Status == "running" {
			p.StartedAt, p.EndedAt = o.At, 0
		} else {
			p.EndedAt = o.At
		}
		r.progress[o.ID] = p
		r.changed = true
		return
	}
	// Bound both captured bytes and overhead from many tiny writes. The
	// original terminal still receives the complete output.
	const maxBytes, maxEntries = 1 << 20, 8192
	if r.bytes > maxBytes || len(o.Bytes) == 0 {
		return
	}
	n := min(len(o.Bytes), maxBytes-r.bytes)
	if r.entries == maxEntries {
		n = 0
	}
	if n > 0 {
		r.logs = append(r.logs, Log{o.Attempt, o.ID, o.At, o.Stream, string(o.Bytes[:n])})
		r.bytes += n
		r.entries++
	}
	if n < len(o.Bytes) {
		r.logs = append(r.logs, Log{o.Attempt, o.ID, o.At, "system", "Run log limit reached. Further output is available only in the terminal."})
		r.bytes = maxBytes + 1
	}
}

func (r *recorder) monitor() {
	tick := time.NewTicker(400 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			r.flush(true)
		case <-r.stop:
			r.flush(false)
			return
		}
	}
}

// Caller holds r.mu.
func (r *recorder) snapshot() []Progress {
	progress := make([]Progress, 0, len(r.progress))
	for _, p := range r.progress {
		// Only snapshots allocate a copy, never the handler's hot path.
		if p.Sample != nil {
			sample := *p.Sample
			p.Sample = &sample
		}
		progress = append(progress, p)
	}
	return progress
}

func (r *recorder) flush(active bool) {
	r.mu.Lock()
	logs := r.logs
	r.logs = nil
	var progress []Progress
	heartbeat := active && (r.changed || time.Since(r.lastBeat) >= 2*time.Second)
	if heartbeat {
		r.changed = false
		progress = r.snapshot()
	}
	r.mu.Unlock()
	if !active && len(logs) == 0 {
		return
	}
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	if len(logs) != 0 {
		if err := r.AppendLogs(ctx, r.id, logs); err != nil {
			r.err = err
		}
	}
	if !active {
		return
	}
	// Poll cancellation promptly without writing every tick during a long
	// command. A progress change always goes out on the next tick.
	var requested bool
	var err error
	if heartbeat {
		requested, err = r.Heartbeat(ctx, r.id, progress)
		if err == nil {
			r.lastBeat = time.Now()
		}
	} else {
		requested, err = r.CancelRequested(ctx, r.id)
	}
	if err != nil {
		r.err = err
	} else if requested {
		r.cancel()
	}
}
