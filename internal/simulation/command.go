package simulation

import (
	"cmp"
	"container/heap"
	"context"
	"fmt"
	"strings"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

// A command may finish physically before its receipt can be reconciled.
// Keep the original lease (including its concurrency permit) until then.
type command struct {
	run              *simRun
	lease            *scheduler.Lease
	cancel           context.CancelFunc
	agent            *simAgent
	slot             int
	end              *alarm
	started, spent   int64
	status           string
	failure          *engine.Failure
	sampled, stopped bool
}

func (s *simulator) start(r *simRun, l *scheduler.Lease) {
	n := &r.nodes[l.Invocation-1]
	s.dequeue(n)
	a := s.agents[l.Agent]
	if ws := n.workspace; ws != nil {
		ws.pin = l.Pin()
		if ws.agent == nil {
			ws.agent = a
			ws.slot = len(a.pins)
			a.pins = append(a.pins, ws)
		}
	}
	s.running++
	n.attempts++
	n.stats.Attempts++
	a.stats.Attempts++
	s.result.Attempts++
	c := &command{run: r, lease: l, agent: a, started: s.now, slot: len(a.active)}
	a.active = append(a.active, c)
	n.current = c
	_, c.cancel = l.Running(context.Background())

	sample := Sample{DurationUs: n.DurationUs, TransferUs: n.TransferUs}
	if n.attempts <= len(n.Attempts) {
		sample = n.Attempts[n.attempts-1]
		c.sampled = true
	}
	c.status = cmp.Or(sample.Status, "passed")
	c.failure = sample.Failure
	duration := s.perturb(c, n, sample)
	if n.Options != nil && n.Options.TimeoutMs > 0 && duration >= n.Options.TimeoutMs*1000 {
		duration = n.Options.TimeoutMs * 1000
		// A latency fault can turn a recorded success into a new failure.
		// A recorded timeout, on the other hand, may already have been caught.
		c.sampled = c.sampled && c.status == "timeout"
		c.status = "timeout"
	}
	s.record("started", r, l.Invocation, l.Agent, "")
	if duration <= s.w.DurationUs-s.now {
		c.end = &alarm{at: s.now + duration, kind: commandDone, command: c, run: r}
		s.schedule(c.end)
	}
}

func (n *simNode) leaveWorkspace() {
	if ws := n.workspace; ws != nil {
		if !n.skipped {
			ws.busy = 0
		}
		ws.remaining--
		if ws.remaining == 0 && ws.run.flow == nil {
			ws.release()
		}
	}
}

func (ws *workspace) release() {
	if ws.agent == nil {
		return
	}
	pins := ws.agent.pins
	last := len(pins) - 1
	pins[ws.slot] = pins[last]
	pins[ws.slot].slot = ws.slot
	pins[last] = nil
	ws.agent.pins = pins[:last]
	ws.pin.Release()
	ws.agent = nil
}

func (s *simulator) dequeue(n *simNode) {
	if a := n.expiry; a != nil {
		if a.index >= 0 {
			heap.Remove(&s.events, a.index)
		}
		n.expiry = nil
	}
	s.queued--
	n.queued = false
	n.stats.QueueUs += s.now - n.queuedAt
}

func (s *simulator) account(c *command) {
	n := &c.run.nodes[c.lease.Invocation-1]
	c.spent = s.now - c.started
	n.execution += c.spent
	n.stats.ExecutionUs += c.spent
	c.agent.stats.BusyUs += c.spent
}

// Remove the original completion on interruption. It must not be delivered
// after another attempt has taken this command's place.
func (s *simulator) halt(c *command) {
	if c.end != nil && c.end.index >= 0 {
		heap.Remove(&s.events, c.end.index)
	}
	c.stopped = true
	s.running--
	s.account(c)
	active := c.agent.active
	last := len(active) - 1
	active[c.slot] = active[last]
	active[c.slot].slot = c.slot
	active[last] = nil
	c.agent.active = active[:last]
}

func (c *command) release() {
	if c.cancel != nil {
		c.cancel()
	}
	c.run.nodes[c.lease.Invocation-1].current = nil
	c.lease.Release()
	c.lease = nil
}

func (s *simulator) stop(c *command, status string) error {
	if status != c.status {
		c.sampled = false
	}
	c.status = status
	s.halt(c)
	if s.down || c.agent.detached {
		s.record("pending", c.run, c.lease.Invocation, c.agent.spec.ID, status)
		s.receipts = append(s.receipts, c)
		return nil
	}
	return s.receive(c)
}

func (s *simulator) receive(c *command) error {
	r, id := c.run, c.lease.Invocation
	n := &r.nodes[id-1]
	c.release()
	s.record("completed", r, id, c.agent.spec.ID, c.status)
	if c.status == "passed" {
		return s.settle(r, id, Outcome{Status: "passed", Attempt: n.attempts}, false)
	}
	s.result.WastedUs += c.spent
	var delay int64
	var event string
	var failure *engine.Failure
	switch c.status {
	case "interrupted":
		// Never infer success or reconstruct a lost mutable workspace.
		recorded := c.sampled && n.attempts < len(n.Attempts)
		if n.recoveries != 0 || n.workspace != nil || strings.HasPrefix(cmp.Or(n.Handler, n.Name), "workspace.") ||
			(n.Recovery != "repeat" && !recorded) {
			s.abort(r, "indeterminate", "command outcome lost")
			return nil
		}
		n.recoveries++
		s.result.Recoveries++
		event = "recovery"
	case "preempted":
		if n.preemptions >= scheduler.MaxPreemptions {
			return fmt.Errorf("step %q exceeds preemption budget", n.Name)
		}
		n.preemptions++
		s.result.Preemptions++
		event = "preempted"
	case "failed":
		failure = c.failure
		if failure == nil {
			failure = &engine.Failure{Kind: "handler"}
		}
		seed := n.Retry.JitterSeed(r.key, engine.ID(id))
		backoff, ok := n.Retry.Backoff(n.attempts-n.recoveries-n.preemptions, failure, seed)
		if ok || c.sampled && n.attempts < len(n.Attempts) && n.Retry == nil && failure.Retryable() {
			s.result.Retries++
			delay = backoff.Microseconds()
			event = "retry"
		}
	case "timeout", "canceled": // Neither outcome consumes an ordinary retry.
		if r.flow != nil {
			// A deadline may have superseded a sampled process failure.
			failure = &engine.Failure{Kind: c.status}
		}
	default:
		return fmt.Errorf("unknown attempt outcome %q", c.status)
	}
	if event == "" {
		// A recorded terminal failure may have been caught. Stopping in
		// the middle of its retry chain, however, is a new failure.
		recorded := c.sampled && n.attempts == len(n.Attempts) && r.Outcome != ""
		outcome := Outcome{Status: "failed", Attempt: n.attempts, Failure: failure}
		return s.settle(r, id, outcome, r.flow == nil && !recorded)
	}
	if c.sampled && n.attempts < len(n.Attempts) {
		delay = cmp.Or(n.Attempts[n.attempts-1].BackoffUs, delay)
	}
	s.record(event, r, id, c.agent.spec.ID, "")
	if delay == 0 {
		return s.activate(r, id)
	}
	s.schedule(&alarm{at: s.now + delay, kind: ready, run: r, id: id})
	return nil
}
