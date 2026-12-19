package forecast

import (
	"nebula/internal/engine"
	"nebula/internal/insights"
	"nebula/internal/runs"
)

// Hints contains optional, already authorized observations. Starts holds
// per-attempt scheduler delays, Deadline the current execution
// turn's Unix microsecond deadline, and Children maps run IDs to remaining us.
type Hints struct {
	Starts   map[engine.ID]Start
	Deadline int64
	Children map[string]int64
	// Limit materializes Steps for IDs Offset+1 through Offset+Limit.
	// Zero includes all IDs. Run predictions always use the whole graph.
	Offset, Limit int
	Only          map[engine.ID]bool // optional sparse selection for explain
}

// Prediction is an approximation as of At (Unix microseconds). Historical
// quantiles and Slow always describe the run/step itself. RemainingUs is time
// from At to finish, including known prerequisites, or zero when unknown.
//
// Source: history (elapsed-conditioned baseline), stage (current step to run
// end or dependency path), progress (reported rate), timer, retry, child,
// queue. Reason: partial (only visible work), signal, child (unknown wait),
// blocked (placement/gate), queue (unknown start), insufficient_history.
// Neither field contains user labels, agent identifiers or raw diagnostics.
type Prediction struct {
	Estimate
	At       int64                  `json:"at"`
	QueueUs  int64                  `json:"queueUs,omitempty"`
	Deadline int64                  `json:"deadline,omitempty"`
	AtRisk   bool                   `json:"atRisk,omitempty"`
	Reason   string                 `json:"reason,omitempty"`
	Steps    map[engine.ID]Estimate `json:"steps,omitempty"`
}

// Live reads a complete, unwindowed inspection without modifying it. Journal
// status wins over scheduler and heartbeat data, which can arrive out of order.
func Live(profile *Profile, d *runs.Detail, now int64, hints Hints) *Prediction {
	if d == nil || d.EndedAt != 0 || d.Status != "running" && d.Status != engine.Waiting {
		return nil
	}
	p := &Prediction{At: now}
	if d.StartedAt > 0 {
		p.Estimate = profile.Run(max(0, now-d.StartedAt))
	}
	if d.Status == "running" {
		p.Deadline = max(0, hints.Deadline)
	}
	for id, start := range hints.Starts {
		if id <= 0 || int(id) > len(d.Nodes) {
			continue
		}
		n := &d.Nodes[id-1]
		if (n.Status == engine.Ready || n.Status == engine.Dispatched) && start.Attempt == n.Attempts &&
			start.StartUs > 0 && (p.QueueUs == 0 || start.StartUs < p.QueueUs) {
			p.QueueUs = start.StartUs
		}
	}
	switch d.Reason {
	case "queue_paused", "no_agent", "draining", "resources", "run_group", "agents_disabled", "agent_disabled":
		p.unknown("blocked")
		return p
	case "capacity", "queue_limit", "run_limit", "concurrency":
		if p.QueueUs <= 0 {
			p.unknown("queue")
			return p
		}
	}
	g := liveGraph{forecast: p, profile: profile, detail: d, hints: hints}
	g.index()
	var path livePath
	for i := range d.Nodes {
		path.include(g.finish(d.Nodes[i].ID))
	}

	switch {
	case g.signal || d.Reason == engine.WaitReasonSignal:
		p.unknown("signal")
	case g.child:
		p.unknown("child")
	default:
		g.predict(path)
		// The coordinator grants a fresh timeout on a durable wake. A whole
		// run prediction is useful for risk only with single-turn evidence.
		if p.Deadline > 0 && !p.AtRisk {
			budget := p.Deadline - now
			p.AtRisk = p.QueueUs > 0 && p.QueueUs >= budget ||
				!g.hasWait && p.Reason == "" && p.RemainingUs > 0 && p.RemainingUs >= budget && profile.singleTurn()
		}
	}
	return p
}

func (p *Prediction) unknown(reason string) {
	if reason == "signal" || reason == "blocked" {
		p.Slow = false
	}
	if reason == "blocked" {
		p.QueueUs = 0
	}
	p.RemainingUs, p.Source, p.Confidence, p.Reason = 0, "", "", reason
}

type liveGraph struct {
	forecast *Prediction
	profile  *Profile
	detail   *runs.Detail
	hints    Hints
	slot     []int
	vertices []liveVertex
	last     liveLookup

	tail          Estimate
	rootProgress  int64
	signal, child bool
	hasWait       bool
	started       bool
}

func (g *liveGraph) predict(path livePath) {
	p := g.forecast
	// Each tail already includes all subsequent work, even branches not yet
	// declared. Never add it to the path. Replace only the wall time covered
	// by the modeled path when explicit throughput changes its duration.
	switch {
	case g.rootProgress > 0:
		p.RemainingUs, p.Source, p.Confidence = g.rootProgress, "progress", "low"
	case g.tail.RemainingUs > 0:
		p.RemainingUs = g.tail.RemainingUs
		p.Source, p.Confidence = g.tail.Source, g.tail.Confidence
	case p.QueueUs > 0 && !g.started && g.detail.Executing == 0:
		// Before the first worker, replace (rather than add to) the
		// historical startup interval. Later queues can overlap other work.
		if work := g.profile.Run(0).RemainingUs - g.profile.StartDelayUs(); work > 0 {
			p.RemainingUs, p.Source, p.Confidence = p.QueueUs+work, "queue", "low"
		}
	}
	if g.rootProgress == 0 && p.RemainingUs > 0 && path.live != path.model {
		p.RemainingUs = path.live + max(0, p.RemainingUs-path.model)
		p.Source, p.Confidence = "progress", "low"
	}
	if path.live > p.RemainingUs || path.live > 0 && path.live == p.RemainingUs && path.source != "stage" {
		if p.RemainingUs == 0 {
			p.Reason = "partial"
		}
		p.RemainingUs, p.Source, p.Confidence = path.live, path.source, "low"
	}
	if p.RemainingUs == 0 {
		p.unknown("insufficient_history")
	} else if path.unknown {
		p.Confidence = "low"
	}
}

// An invocation's ID precedes its consumers, but a pipeline's body can be
// declared *after* a consumer. Link children once and memoize exit times.
// A settled pipeline no longer gates a consumer, even with late race losers.
type liveVertex struct {
	prefix      string
	first, next engine.ID
	startedAt   int64
	visited     bool
	end         livePath
}

// Track a second, history-only path through the same joins. This avoids
// stretching an entire run for a rate change on a noncritical sibling.
type livePath struct {
	live, model int64
	source      string
	unknown     bool // missing a duration
	blocked     bool // cannot project through an external wait
}

func (p *livePath) include(other livePath) {
	if other.live > p.live {
		p.live, p.source = other.live, other.source
	}
	p.model = max(p.model, other.model)
	p.unknown = p.unknown || other.unknown
	p.blocked = p.blocked || other.blocked
}

func (g *liveGraph) vertex(id engine.ID) *liveVertex {
	return &g.vertices[g.slot[id]]
}

func (g *liveGraph) index() {
	nodes := g.detail.Nodes
	// Most of a large inspection may already be settled. Share a zero-cost
	// exit (slot zero) for those nodes, keeping pipelines for name lookup.
	g.slot = make([]int, len(nodes)+1)
	count := 0
	for i := range nodes {
		n := &nodes[i]
		if n.Kind == "step" {
			g.started = g.started || n.CompletedAttempts != 0 || n.Status == "running" || n.Timing != nil && n.StartedAt > 0
		}
		switch n.Status {
		case "pending", engine.Ready, engine.Dispatched, "running", engine.Waiting:
		default:
			if n.Kind != "pipeline" {
				continue
			}
		}
		count++
		g.slot[n.ID] = count
	}
	g.vertices = make([]liveVertex, count+1)
	g.vertices[0].visited = true
	for i := range nodes {
		n := &nodes[i]
		if n.Kind != "pipeline" {
			continue
		}
		v := g.vertex(n.ID)
		v.visited = n.Status != "pending" && n.Status != "running"
		prefix := g.vertex(n.Parent).prefix
		if g.profile != nil && (n.Parent == 0 || prefix != "") && len(prefix)+len(n.Name) < nameLimit {
			v.prefix = prefix + insights.EscapeName(n.Name) + "/"
		}
	}
	for i := len(nodes) - 1; i >= 0; i-- {
		n := &nodes[i]
		if n.Parent == 0 {
			continue
		}
		v, parent := g.vertex(n.ID), g.vertex(n.Parent)
		if !v.visited {
			v.next, parent.first = parent.first, n.ID
		}
		// Nested pipelines have no handler clock. Their earliest observed
		// demand is a better origin than the start of the entire run.
		at := v.startedAt
		if n.QueuedAt > 0 {
			at = n.QueuedAt
		} else if n.Timing != nil {
			at = n.StartedAt
		}
		if len(n.History) > 0 && n.History[0].QueuedAt > 0 {
			at = n.History[0].QueuedAt
		}
		if at > 0 && (parent.startedAt == 0 || parent.startedAt > at) {
			parent.startedAt = at
		}
	}
}

func (g *liveGraph) finish(id engine.ID) livePath {
	v := g.vertex(id)
	if v.visited {
		return v.end
	}
	v.visited = true
	n := &g.detail.Nodes[id-1]
	var path livePath
	for _, dep := range n.Data {
		// During delivery a consumer may still be pending even though
		// a required value failed. Control edges only require settlement.
		switch g.detail.Nodes[dep-1].Status {
		case "failed", "blocked", engine.Canceled:
			return livePath{}
		}
		path.include(g.finish(dep))
	}
	for _, dep := range n.Control {
		path.include(g.finish(dep))
	}
	now := g.forecast.At
	switch n.Kind {
	case "join":
	case "pipeline":
		for child := v.first; child != 0; child = g.vertex(child).next {
			path.include(g.finish(child))
		}
		start := v.startedAt
		if n.Parent == 0 {
			start = g.detail.StartedAt
		}
		if us := ReportedRemaining(n.Progress, start, now); us > 0 && !path.blocked {
			if n.Parent == 0 {
				g.rootProgress = us
			}
			g.record(n.ID, Estimate{RemainingUs: us, Source: "progress", Confidence: "low"})
			path.include(livePath{live: us, source: "progress"})
		}
	case "signal":
		g.signal, path.blocked = true, true
	case "child":
		g.hasWait = true
		us := g.hints.Children[n.ChildID]
		if n.ChildID == "" || us <= 0 {
			g.child, path.blocked = true, true
		} else {
			g.record(id, Estimate{RemainingUs: us, Source: "child", Confidence: "low"})
			path.include(livePath{live: us, model: us, source: "child"})
		}
	case "timer":
		g.hasWait = true
		if us := n.Deadline - now; us > 0 {
			g.record(id, Estimate{RemainingUs: us, Source: "timer", Confidence: "high"})
			path.include(livePath{live: us, model: us, source: "timer"})
		} else {
			path.unknown = true
		}
	case "step":
		g.step(n, &path)
	}
	v.end = path
	return path
}

func (g *liveGraph) record(id engine.ID, e Estimate) {
	offset, limit := g.hints.Offset, g.hints.Limit
	if limit > 0 && (int(id) <= offset || int(id)-offset > limit) || g.hints.Only != nil && !g.hints.Only[id] {
		return
	}
	if g.forecast.Steps == nil {
		size := min(len(g.vertices)-1, 256)
		if limit > 0 {
			size = min(size, limit)
		}
		if g.hints.Only != nil {
			size = min(size, len(g.hints.Only))
		}
		g.forecast.Steps = make(map[engine.ID]Estimate, size)
	}
	g.forecast.Steps[id] = e
}

// A batch of siblings often shares a label and elapsed time (especially
// before dispatch). Reuse the last historical lookup, never live adjustments.
type liveLookup struct {
	prefix, label string
	elapsed       int64
	place         insights.Placement
	work, tail    Estimate
}

// Only anchor tails to actual attempts or known starts. A pending stage
// may be on a different branch, and its own callers can still change.
func (g *liveGraph) stage(tail Estimate, delay int64, delaySource string) {
	if tail.RemainingUs == 0 || delay+tail.RemainingUs <= g.tail.RemainingUs {
		return
	}
	tail.Source = "stage"
	if delay > 0 {
		tail.RemainingUs += delay
		tail.Source, tail.Confidence = delaySource, "low"
	}
	g.tail = tail
}

func (g *liveGraph) step(n *engine.Node, path *livePath) {
	p := g.forecast
	var elapsed, delay, rate int64
	var delaySource string
	switch n.Status {
	case "running":
		if n.Timing != nil && n.StartedAt > 0 && n.EndedAt == 0 {
			elapsed = max(0, p.At-n.StartedAt)
			rate = ReportedRemaining(n.Progress, n.StartedAt, p.At)
		}
	case engine.Waiting:
		g.hasWait = true
		// Timing and progress, if any, belong to the failed attempt.
		delay, delaySource = max(0, n.Deadline-p.At), "retry"
	case engine.Ready, engine.Dispatched:
		if start, ok := g.hints.Starts[n.ID]; ok && start.Attempt == n.Attempts {
			delay, delaySource = start.StartUs, "queue"
		} else if g.hints.Starts != nil {
			// A partial projection cannot assign another ticket's slot.
			path.unknown = true
			return
		}
	}
	var e Estimate
	prefix := g.vertex(n.Parent).prefix
	if g.profile != nil && (n.Parent == 0 || prefix != "") && len(prefix)+len(n.Name) <= nameLimit {
		place := insights.PlacementOf(n)
		if g.last.prefix != prefix || g.last.label != n.Name || g.last.elapsed != elapsed || g.last.place != place {
			name := prefix + insights.EscapeName(n.Name)
			g.last = liveLookup{prefix: prefix, label: n.Name, elapsed: elapsed, place: place}
			g.last.work, g.last.tail = g.profile.Stage(name, elapsed, place)
		}
		e = g.last.work
		if n.Status == "running" || n.Status == engine.Waiting || delay > 0 {
			g.stage(g.last.tail, delay, delaySource)
		}
	}
	model := e.RemainingUs
	if delaySource == "queue" {
		e.StartUs, e.Source, e.Confidence = delay, "queue", "low"
	}
	if rate > 0 {
		e.RemainingUs, e.Source, e.Confidence = rate, "progress", "low"
		if model == 0 {
			model = rate
		}
	}
	// A running attempt must finish in this turn, even when the complete
	// run also includes a durable sleep, signal or child wait.
	if p.Deadline > 0 && n.Status == "running" && e.RemainingUs > 0 && e.RemainingUs >= p.Deadline-p.At {
		p.AtRisk = true
	}
	if e.RemainingUs == 0 {
		path.unknown = true
		if n.Status == engine.Waiting && delay > 0 {
			path.include(livePath{live: delay, model: delay, source: "retry"})
		}
		if e.Slow || e.StartUs > 0 {
			g.record(n.ID, e)
		}
		return
	}
	if delay > 0 {
		e.Source, e.Confidence = delaySource, "low"
	} else if path.live > 0 {
		e.Source, e.Confidence = "stage", "low"
	} else if n.Status != "running" {
		e.Confidence = "low"
	}
	if e.Source != "history" && e.Source != "stage" {
		path.source = e.Source
	} else if path.source == "" || path.source == "timer" {
		path.source = "stage"
	}
	path.live += delay + e.RemainingUs
	path.model += delay + model
	if path.unknown || path.blocked {
		e.RemainingUs, e.Confidence = 0, "low"
	} else {
		e.RemainingUs = path.live
	}
	g.record(n.ID, e)
}

// ReportedRemaining projects from the report's timestamp. A report
// from before this attempt, or one whose projection is already spent, is
// not evidence of current throughput. Avoid multiplying two int64 counters.
func ReportedRemaining(p *engine.Progress, start, now int64) int64 {
	if p == nil || start <= 0 || p.At <= start || p.At > now || p.Completed <= 0 || p.Completed >= p.Total {
		return 0
	}
	us := float64(p.At-start)*float64(p.Total-p.Completed)/float64(p.Completed) - float64(now-p.At)
	if us <= 0 || us >= 1<<53 {
		return 0
	}
	return int64(us)
}
