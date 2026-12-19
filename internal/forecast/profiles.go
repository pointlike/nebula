// Package forecast estimates wall and worker time from terminal run statistics.
package forecast

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"nebula/internal/engine"
	"nebula/internal/insights"
)

// Store supplies newest-first, public statistics. No journal, inputs or logs
// are needed to make a prediction.
type Store interface {
	ScanStats(context.Context, insights.Query, func(insights.Projection)) error
}

type Estimate struct {
	TypicalUs     int64  `json:"typicalUs,omitempty"`
	P90Us         int64  `json:"p90Us,omitempty"`
	P95Us         int64  `json:"p95Us,omitempty"`
	RemainingUs   int64  `json:"remainingUs,omitempty"`
	StartUs       int64  `json:"startUs,omitempty"` // projected delay for this queued invocation
	Samples       int    `json:"samples"`
	Confidence    string `json:"confidence,omitempty"`
	Source        string `json:"source,omitempty"`
	Slow          bool   `json:"slow,omitempty"`
	RevisionMatch bool   `json:"revisionMatch,omitempty"`
}

const (
	historyLimit = 64 // newest projections and maximum samples per series
	minEvidence  = 3  // distinct successful runs
	cacheLimit   = 32
	cacheTTL     = 15 * time.Second
	nameLimit    = 1024 // bytes per retained label
	stepLimit    = 512  // qualified names per scan, including children
)

type scope struct{ project, pipeline string }

type Service struct {
	store Store
	mu    sync.Mutex
	cache map[scope]*entry
}

type entry struct {
	expires time.Time
	ready   chan struct{}
	roots   map[string]*history // "" is the top-level run
	err     error
}

func New(store Store) *Service {
	return &Service{store: store, cache: make(map[scope]*entry)}
}

// Profile is an immutable view of one pipeline's recent history.
type Profile struct {
	h        *history
	revision string
}

func (s *Service) Profile(ctx context.Context, id insights.Identity) (*Profile, error) {
	return s.profile(ctx, id, "")
}

// Child selects just the child runs whose actual root matches root. Catalog
// children inherit the parent's pipeline key; standalone runs use their own.
func (s *Service) Child(ctx context.Context, id insights.Identity, root string) (*Profile, error) {
	if root == "" {
		return &Profile{}, nil
	}
	if id.Project == "" {
		id.Pipeline = root
	}
	return s.profile(ctx, id, root)
}

func (s *Service) profile(ctx context.Context, id insights.Identity, root string) (*Profile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if id.Pipeline == "" || len(id.Project) > nameLimit || len(id.Pipeline) > nameLimit || len(root) > nameLimit {
		return &Profile{}, nil
	}
	key := scope{id.Project, id.Pipeline}
	now := time.Now()
	s.mu.Lock()
	e := s.cache[key]
	if e != nil && now.Before(e.expires) {
		s.mu.Unlock()
		// Share a cold scan without holding the cache lock or ignoring the
		// waiting caller's deadline.
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-e.ready:
		}
	} else {
		if e == nil && len(s.cache) == cacheLimit {
			var oldest scope
			var expiry time.Time
			for k, v := range s.cache {
				if expiry.IsZero() || v.expires.Before(expiry) {
					oldest, expiry = k, v.expires
				}
			}
			delete(s.cache, oldest)
		}
		e = &entry{expires: now.Add(cacheTTL), ready: make(chan struct{})}
		s.cache[key] = e
		s.mu.Unlock()

		e.err = e.load(ctx, s.store, insights.Query{
			Project: id.Project, ExactProject: true, Pipeline: id.Pipeline, Limit: historyLimit, To: now.UnixMicro(),
		})
		if e.err != nil {
			s.mu.Lock()
			if s.cache[key] == e {
				delete(s.cache, key)
			}
			s.mu.Unlock()
		}
		close(e.ready)
	}
	if e.err != nil {
		return nil, e.err
	}
	return &Profile{h: e.roots[root], revision: id.Revision}, nil
}

type history struct {
	wall   series
	steps  map[string]*stepHistory
	short  map[string]*stepHistory
	review Review
}

type stepHistory struct{ work, tail series }

// Keep only timing and cohort metadata. Calls in one run share the
// same stamp, so even a large fan-out cannot create high confidence alone.
type stamp struct {
	revision   string
	started    int64
	delay      int64 // -1 when the first start was not recorded
	singleTurn bool
}

type sample struct {
	run       *stamp
	us        int64
	placement *insights.Placement
}

type series []sample

func (e *entry) load(ctx context.Context, store Store, q insights.Query) error {
	e.roots = make(map[string]*history)
	rows, names := 0, 0
	err := store.ScanStats(ctx, q, func(p insights.Projection) {
		// Also check the projected identity: an empty project matches only
		// standalone history, even on stores without an exact-project index.
		rows++
		if rows > historyLimit || p.Project != q.Project || p.Pipeline != q.Pipeline ||
			p.Status != "passed" || len(p.Revision) > nameLimit {
			return
		}
		root := ""
		if engine.IsChildID(p.ID) {
			if p.Root == "" || len(p.Root) > nameLimit {
				return // Older children have no reliable root identifier.
			}
			root = p.Root
		}
		h := e.roots[root]
		if h == nil {
			h = &history{steps: make(map[string]*stepHistory), short: make(map[string]*stepHistory)}
			e.roots[root] = h
		}
		names += h.observe(p, stepLimit-names)
	})
	if err != nil {
		return err
	}
	for _, h := range e.roots {
		h.review = backtest(h.wall)
		if h.short != nil {
			for name, step := range h.steps {
				label := name[strings.LastIndexByte(name, '/')+1:]
				label = strings.ReplaceAll(strings.ReplaceAll(label, "~1", "/"), "~0", "~")
				if _, seen := h.short[label]; seen {
					step = nil // ambiguous
				}
				h.short[label] = step
			}
		}
	}
	return nil
}

// Never train wall time on a human response or a cache hit. Measured,
// unaffected worker calls are still useful. Return the number of new names.
func (h *history) observe(p insights.Projection, budget int) int {
	r := &stamp{revision: p.Revision, started: p.StartedAt, delay: -1, singleTurn: p.SingleTurn}
	if d := p.StartDelayUs; d != nil && *d >= 0 && *d <= p.DurationUs {
		r.delay = *d
	}
	wall := p.DurationUs > 0 && p.SignalWaitUs == 0 && p.SignalsReceived == 0 && p.SignalsTimedOut == 0
	fresh := len(p.Steps)
	for name, d := range p.Steps {
		if d.CacheHits > 0 {
			wall = false
		}
		if fresh > budget && h.steps[name] != nil {
			fresh--
		}
	}
	if wall {
		h.wall = append(h.wall, sample{run: r, us: p.DurationUs})
	}
	before := len(h.steps)
	for name, d := range p.Steps {
		step := h.steps[name]
		if step == nil {
			// Admit new names together, never a map-order-dependent subset.
			if fresh > budget || len(name) > nameLimit {
				h.short = nil // Incomplete names cannot prove uniqueness.
				continue
			}
			step = &stepHistory{}
			h.steps[name] = step
		}
		// Mixed outcomes and retry work cannot be separated from successful
		// first attempts in a distribution of individual call durations.
		if d.Passed == 0 || d.Failed+d.Canceled+d.Blocked+d.CacheHits+d.Retries+d.Preemptions+d.Recoveries != 0 {
			continue
		}
		var place *insights.Placement
		if d.Placement != (insights.Placement{}) && len(d.Placement.Agent)+len(d.Placement.Pool) <= nameLimit {
			place = new(d.Placement)
		}
		step.work.addCalls(r, d.Durations, place)
		if wall && d.TailUs > 0 && d.TailUs <= p.DurationUs {
			step.tail = append(step.tail, sample{r, d.TailUs, place})
		}
	}
	return len(h.steps) - before
}

// Sample across demand order rather than retaining a wide invocation array
// or letting its first calls crowd every other run out of the history.
func (s *series) addCalls(r *stamp, calls []int64, place *insights.Placement) {
	n := min(4, len(calls), historyLimit-len(*s))
	for i := range n {
		if us := calls[(2*i+1)*len(calls)/(2*n)]; us > 0 {
			*s = append(*s, sample{r, us, place})
		}
	}
}

func (p *Profile) Run(elapsedUs int64) Estimate {
	if p == nil || p.h == nil {
		return Estimate{}
	}
	return p.h.wall.estimate(p.revision, elapsedUs, insights.Placement{})
}

// A coordinator timeout covers one execution turn. Only compare it to a
// run-wide estimate when the whole comparable cohort ran without suspending.
func (p *Profile) singleTurn() bool {
	if p == nil || p.h == nil {
		return false
	}
	rev := p.h.wall.selectRevision(p.revision)
	n := 0
	for _, v := range p.h.wall {
		if rev == "" || v.run.revision == rev {
			if !v.run.singleTurn {
				return false
			}
			n++
		}
	}
	return n >= minEvidence
}

// Stage returns worker time and wall time through run completion for an
// exact qualified path. Never reinterpret a missing path as a display label.
// Only a unique step start can anchor the tail, including later branches.
func (p *Profile) Stage(name string, elapsedUs int64, place insights.Placement) (work, tail Estimate) {
	if p != nil && p.h != nil {
		if step := p.h.steps[name]; step != nil {
			work = step.work.estimate(p.revision, elapsedUs, place)
			tail = step.tail.estimate(p.revision, elapsedUs, place)
		}
	}
	return work, tail
}

// StartDelayUs uses only recorded first starts in the selected run cohort.
// It includes orchestration and admission, never a sum of parallel queues.
func (p *Profile) StartDelayUs() int64 {
	if p == nil || p.h == nil {
		return 0
	}
	rev := p.h.wall.selectRevision(p.revision)
	var delays [historyLimit]int64
	n := 0
	for _, v := range p.h.wall {
		if v.run.delay >= 0 && (rev == "" || v.run.revision == rev) {
			delays[n] = v.run.delay
			n++
		}
	}
	slices.Sort(delays[:n])
	return median(delays[:n])
}

// Prefer even sparse exact history unless broadening would supply enough
// independent evidence to make a point estimate.
func (s series) selectRevision(revision string) string {
	if revision == "" {
		return ""
	}
	var last *stamp
	total, matched := 0, 0
	for _, v := range s {
		if v.run != last {
			last = v.run
			total++
			if last.revision == revision {
				matched++
				if matched >= minEvidence {
					return revision
				}
			}
		}
	}
	if matched > 0 && total < minEvidence {
		return revision
	}
	return ""
}

// Prefer the assigned worker, then identical resource requests and pool,
// then all placements. Never let a single fan-out establish a cohort.
func (s series) placement(rev string, want insights.Placement) insights.Placement {
	if want == (insights.Placement{}) {
		return want
	}
	var last *stamp
	exact, pool := 0, 0
	for _, v := range s {
		if v.run == last || v.placement == nil || rev != "" && v.run.revision != rev {
			continue
		}
		last = v.run
		got := *v.placement
		if want.Agent != "" && got == want {
			exact++
			if exact == minEvidence {
				return want
			}
		}
		got.Agent = want.Agent
		if got == want {
			pool++
		}
	}
	if pool >= minEvidence {
		want.Agent = ""
		return want
	}
	return insights.Placement{}
}

func (s series) estimate(revision string, elapsedUs int64, place insights.Placement) Estimate {
	if len(s) == 0 {
		return Estimate{}
	}
	rev := s.selectRevision(revision)
	match := s.placement(rev, place)
	elapsedUs = max(0, elapsedUs)
	var data [historyLimit]int64
	var last *stamp
	n, survivors, runs := 0, 0, 0
	var previous *stamp
	for _, v := range s {
		if rev != "" && v.run.revision != rev {
			continue
		}
		if match != (insights.Placement{}) {
			if v.placement == nil {
				continue
			}
			got := *v.placement
			if match.Agent == "" {
				got.Agent = ""
			}
			if got != match {
				continue
			}
		}
		if v.run != previous {
			runs++
			previous = v.run
		}
		data[n] = v.us
		n++
		if v.us > elapsedUs && last != v.run {
			survivors++
			last = v.run
		}
	}
	values := data[:n]
	slices.Sort(values)
	e := Estimate{
		TypicalUs: median(values), P90Us: values[(90*n-1)/100], P95Us: values[(95*n-1)/100],
		Samples: n, Confidence: "low", Source: "history", RevisionMatch: rev != "",
	}
	e.Slow = runs >= minEvidence && elapsedUs > e.P90Us
	if survivors >= minEvidence {
		// Conditional median, not a countdown to the unconditional median.
		first, _ := slices.BinarySearch(values, elapsedUs+1)
		e.RemainingUs = median(values[first:]) - elapsedUs
		e.Confidence = "medium"
		if survivors >= 10 && rev == revision && e.P90Us-e.TypicalUs <= e.TypicalUs {
			e.Confidence = "high"
		}
	}
	return e
}

// median accepts sorted nonnegative durations.
func median(values []int64) int64 {
	n := len(values)
	if n == 0 {
		return 0
	}
	lo, hi := values[(n-1)/2], values[n/2]
	return lo + (hi-lo)/2
}
