package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// MaxChildDepth limits nesting, counting the root as depth zero.
const MaxChildDepth = 32

// ChildWake is the fallback Unix microsecond deadline for child-only waits.
// 9999-12-31T23:59:59Z is exactly representable in JavaScript.
const ChildWake int64 = 253402300799000000

const childPrefix = "child-"

var errChildRunner = errors.New("child runs are not configured")

// ChildID identifies the same child across retries of a parent wake or launch.
func ChildID(parent string, invocation ID) string {
	return childPrefix + digest([]byte("nebula:child:v1\x00"+parent+"\x00"+strconv.Itoa(int(invocation))))
}

// IsChildID reports whether id belongs to the reserved child run namespace.
func IsChildID(id string) bool {
	sum, ok := strings.CutPrefix(id, childPrefix)
	return ok && digestPattern.MatchString(sum)
}

// ChildRequest registers a durable wait. Replay reconstructs the exact
// private input from the command, checking its hash before any live launch.
type ChildRequest struct {
	Invocation ID              `json:"invocation"`
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	InputHash  string          `json:"inputHash"`
	Input      json.RawMessage `json:"-"`
}

func sameChild(a, b ChildRequest) bool {
	return a.Invocation == b.Invocation && a.ID == b.ID && a.Name == b.Name && a.InputHash == b.InputHash
}

func (t *Trace) registerChild(c ChildRequest, at int64) error {
	if c.Invocation < 1 || int(c.Invocation) > len(t.Nodes) || at <= 0 ||
		!IsChildID(c.ID) || !digestPattern.MatchString(c.InputHash) {
		return fmt.Errorf("invalid child request for invocation %d", c.Invocation)
	}
	n := &t.Nodes[c.Invocation-1]
	if n.Kind != "child" || n.Name != c.Name || n.Status != "pending" {
		return fmt.Errorf("unexpected child request for invocation %d", c.Invocation)
	}
	if err := t.ready(n); err != nil {
		return err
	}
	n.Status, n.ChildID = Waiting, c.ID
	n.Timing = &Timing{StartedAt: at}
	t.children++
	return nil
}

func (t *Trace) checkChildren(e Event) error {
	if len(e.Results) == 0 || len(e.Results) > t.children || e.Signal != nil || len(e.Timers) != 0 ||
		len(e.Attempts) != 0 || len(e.Authorizations) != 0 || len(e.Invocations) != 0 ||
		len(e.Settled) != 0 || len(e.Observations) != 0 || e.Joined || e.Queued {
		return errors.New("invalid child completion")
	}
	seen := make(map[ID]bool, len(e.Results))
	for i := range e.Results {
		r := &e.Results[i]
		id := r.Invocation
		if id <= 0 || int(id) > len(t.Nodes) || seen[id] {
			return fmt.Errorf("unexpected child result for invocation %d", id)
		}
		seen[id] = true
		n := &t.Nodes[id-1]
		if n.Kind != "child" || n.Status != Waiting || e.At < n.StartedAt ||
			r.Attempt != 0 || r.RetryAt != 0 || r.Timing != nil || r.Usage != nil || r.Cache != nil ||
			r.status() == "" || r.Error == "" && r.Failure != nil || r.Output != nil && !json.Valid(r.Output) {
			return fmt.Errorf("invalid child result for invocation %d", id)
		}
	}
	return nil
}

func (t *Trace) resolveChildren(e Event) {
	for i := range e.Results {
		r := &e.Results[i]
		n := &t.Nodes[r.Invocation-1]
		n.Status, n.Error, n.Failure = r.status(), r.Error, r.Failure
		n.endWait(e.At)
	}
	t.children -= len(e.Results)
}

func (s *execution) pollChildren(ctx context.Context) ([]Result, error) {
	// Compact only at the live boundary. A replay may have consumed many
	// partial deliveries; preserve demand order and never scan unrelated nodes.
	if len(s.children) != s.trace.children {
		s.children = slices.DeleteFunc(s.children, func(c ChildRequest) bool {
			return s.trace.Nodes[c.Invocation-1].Status != Waiting
		})
	}
	results, err := s.run.Children(ctx, s.children)
	if err := s.checkPoll(ctx, err); err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return nil, nil
	}
	return s.deliverChildren(ctx, results)
}

func (s *execution) deliverChildren(ctx context.Context, results []Result) ([]Result, error) {
	replay := s.replaying()
	for i := range results {
		r := &results[i]
		if !replay {
			// A child name (even "exec") is not trusted handler provenance.
			// The parent store writes its own checkpoint for this delivery.
			r.Handler, r.Checkpoint = "", nil
		}
		if r.Error == "" && len(r.Output) == 0 {
			return nil, fmt.Errorf("missing child result for invocation %d", r.Invocation)
		}
	}
	e := Event{Kind: ChildCompleted, At: s.timestamp(), Results: results}
	if err := s.commit(ctx, e); err != nil {
		if errors.Is(err, ErrCanceled) {
			return nil, s.cancelClaim(ctx, err)
		}
		return nil, err
	}
	if replay && s.run.VerifyChild != nil {
		for _, result := range results {
			if result.Error == "" {
				id := s.trace.Nodes[result.Invocation-1].ChildID
				if err := s.run.VerifyChild(ctx, id, result.Output); err != nil {
					return nil, fmt.Errorf("recover child %q: %w", id, err)
				}
			}
		}
	}
	if s.trace.children == 0 {
		s.children = nil
	}
	return results, nil
}
