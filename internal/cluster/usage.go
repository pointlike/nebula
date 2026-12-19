package cluster

import (
	"cmp"
	"container/list"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"nebula/internal/engine"
	"nebula/internal/local"
	"nebula/internal/resource"
)

// LiveUsage is an advisory snapshot. Identity and receipt time are always
// assigned by the coordinator, never taken from an agent's report.
type LiveUsage struct {
	Agent      string         `json:"agent"`
	Run        string         `json:"run"`
	Invocation int            `json:"invocation"`
	Attempt    int            `json:"attempt"`
	At         int64          `json:"at"`
	Usage      resource.Usage `json:"usage"`
}

type report struct {
	Token    string          `json:"token"`
	Usage    resource.Usage  `json:"usage,omitzero"`
	Progress engine.Progress `json:"progress,omitzero"`
}

type reportBatch []report

// Keep optional samples small even on input. A malformed batch is discarded
// without turning a heartbeat into a transport error.
func (b *reportBatch) UnmarshalJSON(data []byte) error {
	*b = nil
	if len(data) <= maxReports*512 {
		var rows []report
		if json.Unmarshal(data, &rows) == nil && len(rows) <= maxReports {
			*b = slices.DeleteFunc(rows, func(r report) bool { return !r.Usage.Valid() && !r.Progress.Valid() })
		}
	}
	return nil
}

type probe struct {
	read     func() resource.Usage
	progress func() engine.Progress
	token    string    // remote: correlate with the existing offer
	latest   LiveUsage // embedded: read directly by the coordinator
}

// One round-robin sampler per agent bounds both procfs work and wire traffic.
// No file access or channel sends under the registry lock.
const maxReports = 32

type sampler struct {
	mu     sync.Mutex
	active list.List // *probe
}

func (s *sampler) add(p *probe) func() {
	s.mu.Lock()
	e := s.active.PushBack(p)
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.active.Remove(e)
		s.mu.Unlock()
	}
}

// Register only on the first report, including for Go handlers without a
// process probe. Poll the latest value on the existing bounded agent tick;
// a dropped heartbeat can be retried without queuing individual reports.
func (s *sampler) withProgress(ctx context.Context, token string) (context.Context, func()) {
	var mu sync.Mutex
	var latest engine.Progress
	var remove func()
	var closed bool
	read := func() engine.Progress {
		mu.Lock()
		defer mu.Unlock()
		return latest
	}
	ctx = engine.WithProgressReporter(ctx, func(p engine.Progress) {
		mu.Lock()
		defer mu.Unlock()
		if closed || p.At < latest.At {
			return
		}
		latest = p
		if remove == nil {
			remove = s.add(&probe{token: token, progress: read})
		}
	})
	return ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		closed = true
		if remove != nil {
			remove()
		}
	}
}

func (s *sampler) run(ctx context.Context, send func([]report)) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if reports := s.sample(); len(reports) > 0 {
				send(reports)
			}
		}
	}
}

func (s *sampler) sample() []report {
	var batch [maxReports]*probe
	s.mu.Lock()
	n := min(len(batch), s.active.Len())
	for i := range n {
		e := s.active.Front()
		batch[i] = e.Value.(*probe)
		s.active.MoveToBack(e)
	}
	s.mu.Unlock()

	var reports []report
	for _, p := range batch[:n] {
		if p.token != "" {
			if reports == nil {
				reports = make([]report, 0, n)
			}
			r := report{Token: p.token}
			if p.progress != nil {
				r.Progress = p.progress()
			} else {
				r.Usage = p.read()
			}
			reports = append(reports, r)
		} else {
			u := p.read()
			s.mu.Lock()
			p.latest.At, p.latest.Usage = time.Now().UnixMicro(), u
			s.mu.Unlock()
		}
	}
	return reports
}

// Drop the entire sample unless the writer is idle. In particular never use
// link.send, which reserves queue space for control and fences a wedged peer.
func (a *Agent) sendUsage(reports []report) {
	if !a.mu.TryLock() {
		return
	}
	l := a.conn
	a.mu.Unlock()
	if l != nil {
		select {
		case l.reports <- reports:
		default:
		}
	}
}

func (h *Hub) recordUsage(p *peer, reports []report) {
	if !h.mu.TryLock() {
		return
	}
	type delivery struct {
		ctx    context.Context
		sample engine.Progress
	}
	var progress []delivery
	at := time.Now().UnixMicro()
	for _, r := range reports {
		o := p.pending[r.Token]
		if o == nil || !o.started || o.received {
			continue
		}
		if o.live != nil && r.Usage.Valid() {
			o.live.At, o.live.Usage = at, r.Usage
		}
		if o.progress != nil && !o.stopping && r.Progress.At > o.progressAt && r.Progress.Valid() {
			// Agent time only orders samples within this token. The public
			// timestamp, run, invocation and attempt come from this host.
			o.progressAt = r.Progress.At
			progress = append(progress, delivery{o.progress, r.Progress})
		}
	}
	h.mu.Unlock()
	for _, d := range progress {
		engine.ReportProgress(d.ctx, d.sample)
	}
}

// WithLocalUsage binds the embedded agent's sampler to the coordinator
// lifetime. Call once at startup and pass the context to observed runs.
func (h *Hub) WithLocalUsage(ctx context.Context) context.Context {
	go h.local.run(ctx, nil)
	return local.WithSampler(ctx, func(ctx context.Context, read func() resource.Usage) func() {
		run, id, attempt := engine.ObservedAttempt(ctx)
		if id == 0 {
			return func() {}
		}
		return h.local.add(&probe{
			read:   read,
			latest: LiveUsage{Agent: "local", Run: run, Invocation: int(id), Attempt: attempt},
		})
	})
}

// LiveUsage returns recent samples for active attempts, optionally by run.
// It performs no sampling and never includes credentials or host identifiers.
func (h *Hub) LiveUsage(run string) []LiveUsage {
	var out []LiveUsage
	cutoff := time.Now().Add(-3 * heartbeat).UnixMicro()
	include := func(v *LiveUsage) {
		if v != nil && v.At > cutoff && (run == "" || v.Run == run) {
			out = append(out, *v)
		}
	}
	h.local.mu.Lock()
	for e := h.local.active.Front(); e != nil; e = e.Next() {
		include(&e.Value.(*probe).latest)
	}
	h.local.mu.Unlock()
	h.mu.Lock()
	for _, p := range h.peers {
		if p.conn != nil {
			for _, o := range p.pending {
				include(o.live)
			}
		}
	}
	h.mu.Unlock()
	slices.SortFunc(out, func(a, b LiveUsage) int {
		return cmp.Or(cmp.Compare(a.Run, b.Run), cmp.Compare(a.Invocation, b.Invocation), cmp.Compare(a.Attempt, b.Attempt))
	})
	return out
}
