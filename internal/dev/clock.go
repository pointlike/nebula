package dev

import (
	"cmp"
	"container/heap"
	"context"
	"encoding/json"

	"nebula/internal/engine"
)

const maxDelayMs = 36500 * 24 * 60 * 60 * 1000

// Only virtual waits and retry backoffs move this clock. Tie-break by
// dispatch order, not map iteration or wall time.
type deadlines []*request

func (d deadlines) Len() int { return len(d) }
func (d deadlines) Less(i, j int) bool {
	return d[i].DueMs < d[j].DueMs || d[i].DueMs == d[j].DueMs && d[i].order < d[j].order
}
func (d deadlines) Swap(i, j int) { d[i], d[j] = d[j], d[i] }
func (d *deadlines) Push(x any)   { *d = append(*d, x.(*request)) }
func (d *deadlines) Pop() any {
	last := len(*d) - 1
	r := (*d)[last]
	(*d)[last] = nil
	*d = (*d)[:last]
	return r
}

func (s *session) schedule(ctx context.Context, r *request) {
	r.Status = "waiting"
	if r.Kind == "timer" {
		r.Source = "clock"
		r.reply = Reply{Output: json.RawMessage("null")}
		heap.Push(&s.queue, r)
		return
	}
	v := s.nodes[r.ID-1]
	reply, found := s.Fixtures.next(v, s.cursors)
	var failure *engine.Failure
	r.Source = "fixture"
	if list := s.Overrides[r.ID]; r.Attempts < len(list) && !list[r.Attempts].Missing {
		reply, found = list[r.Attempts], true
		r.Source = "interactive"
	}
	if !found && r.Kind == "step" {
		switch handler := cmp.Or(v.Handler, v.Name); handler {
		case "sha256", "lineCount", "log":
			if fn := s.Builtins[handler]; fn != nil {
				res, err := fn(ctx, r.cmd.Input)
				reply.Output, found, r.Source = res.Output, true, "builtin"
				if err != nil {
					reply.Error = err.Error()
					if engine.IsInvalidInput(err) {
						failure = &engine.Failure{Kind: "invalid-input"}
					} else if engine.IsInvalidResult(err) {
						failure = &engine.Failure{Kind: "invalid-result"}
					}
				}
			}
		}
	}
	if !found || reply.Missing {
		r.Status, r.Source = "missing", ""
		if r.Kind != "signal" || r.DueMs > max(s.NowMs, s.ThroughMs) {
			return
		}
		reply, r.Source = Reply{Timeout: true}, "clock"
	}
	arrival := max(s.NowMs, reply.AtMs)
	if r.Kind == "signal" {
		if reply.Timeout || r.DueMs <= arrival {
			reply = Reply{Output: json.RawMessage(`{"status":"timeout"}`)}
		} else {
			if reply.Error == "" {
				raw := append([]byte(`{"status":"received","data":`), reply.Output...)
				reply.Output = append(raw, '}')
			}
			r.DueMs = arrival
		}
	} else if opts := r.cmd.Options; r.Kind == "step" && opts != nil && opts.TimeoutMs > 0 && arrival-s.NowMs >= opts.TimeoutMs {
		r.DueMs = s.NowMs + opts.TimeoutMs
		reply = Reply{Error: engine.ErrAttemptTimeout.Error()}
		failure = &engine.Failure{Kind: "timeout"}
	} else {
		r.DueMs = arrival
	}
	if r.Kind == "step" && reply.Error != "" && failure == nil {
		failure = &engine.Failure{Kind: "handler", ExitCode: reply.ExitCode}
		if failure.ExitCode != nil {
			failure.Kind = "process"
		}
	}
	r.Status = "waiting"
	r.reply, r.failure = reply, failure
	heap.Push(&s.queue, r)
}

func (s *session) next(ctx context.Context) []engine.Result {
	for len(s.queue) > 0 && ctx.Err() == nil {
		r := s.queue[0]
		if !s.Auto && r.DueMs > s.ThroughMs {
			return nil
		}
		heap.Pop(&s.queue)
		s.NowMs = r.DueMs
		if r.Status == "retrying" {
			s.schedule(ctx, r)
			continue
		}
		if r.Kind == "step" {
			r.Attempts++
		}
		if r.failure != nil && r.cmd.Retry != nil {
			seed := r.cmd.Retry.JitterSeed(cmp.Or(s.From, "dev"), r.ID)
			if delay, ok := r.cmd.Retry.Backoff(r.Attempts, r.failure, seed); ok {
				r.Status = "retrying"
				r.DueMs += delay.Milliseconds()
				heap.Push(&s.queue, r)
				continue
			}
		}
		result := engine.Result{
			Invocation: r.ID, Output: r.reply.Output, Error: r.reply.Error,
			Attempt: r.Attempts, Failure: r.failure,
		}
		s.complete(r, result)
		return []engine.Result{result}
	}
	return nil
}
