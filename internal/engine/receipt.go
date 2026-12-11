package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"nebula/internal/resource"
)

// ErrOutcomeLost is the executor's explicit report of a missing outcome.
// ErrIndeterminate alone can also mean invalid evidence and never opts in.
var ErrOutcomeLost = fmt.Errorf("execution outcome lost: %w", ErrIndeterminate)

func outcomeLost(err error) bool {
	var protocol protocolError
	return errors.Is(err, ErrOutcomeLost) && !errors.Is(err, context.Canceled) &&
		!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, ErrCanceled) &&
		!errors.Is(err, ErrConflict) && !errors.Is(err, ErrDiverged) && !errors.As(err, &protocol)
}

func (v Invocation) checkRecovery(policy string) error {
	switch policy {
	case "", "stop":
		return nil
	case "repeat":
		if v.Kind != "step" || strings.HasPrefix(v.target(), "workspace.") {
			return fmt.Errorf("invocation %d: recovery repeat requires an unscoped step", v.ID)
		}
		return nil
	default:
		return fmt.Errorf("invocation %d: invalid recovery policy %q", v.ID, policy)
	}
}

// Receipt is evidence for an existing authorization, never a new attempt.
type Receipt struct {
	Output    json.RawMessage
	Usage     *resource.Usage
	Cache     *CacheInfo
	Failure   error
	Committed func()
}

// Acknowledgeable reports whether the committed result permits an agent to
// discard its receipt. A cancellation before start has no attempt number.
func (r *Result) Acknowledgeable() bool {
	return r.Attempt > 0 && (r.Failure == nil || r.Failure.Kind != "indeterminate" && r.Failure.Kind != "interrupted")
}

// Reconcile checks one remote authorization. Return ErrOutcomeLost only
// after ruling out a receipt. Invalid evidence must return ErrIndeterminate.
type Reconcile func(context.Context, string, Node) (Receipt, error)

func (s *execution) receipt(ctx context.Context, n *Node) (Result, error) {
	if n.Agent == "" || n.Agent == "local" {
		return Result{}, ErrOutcomeLost
	}
	if s.run.Reconcile == nil {
		return Result{}, ErrIndeterminate
	}
	receipt, err := s.run.Reconcile(ctx, s.id, *n)
	if err != nil {
		if (len(receipt.Output) != 0 || receipt.Failure != nil) && errors.Is(err, ErrOutcomeLost) {
			return Result{}, ErrIndeterminate
		}
		return Result{}, err
	}
	r := Result{Invocation: n.ID, Attempt: n.Attempts, Output: receipt.Output, Usage: receipt.Usage, Cache: receipt.Cache}
	if receipt.Failure != nil {
		if len(r.Output) != 0 || errors.Is(receipt.Failure, ErrIndeterminate) {
			return Result{}, ErrIndeterminate
		}
		r.Error, r.Failure = cmp.Or(receipt.Failure.Error(), "step failed"), classify(receipt.Failure)
		if r.Failure.Kind == "indeterminate" {
			return Result{}, receipt.Failure
		}
	} else {
		if !json.Valid(r.Output) {
			return Result{}, ErrIndeterminate
		}
		if s.verify != nil {
			if err := s.verify(ctx, n.target(), r.Output); err != nil {
				return Result{}, fmt.Errorf("%w: %v", ErrIndeterminate, err)
			}
		}
	}
	if receipt.Committed != nil {
		if s.committed == nil {
			s.committed = make(map[ID]func())
		}
		s.committed[n.ID] = receipt.Committed
	}
	return r, nil
}

// Check every authorization before deciding to repeat any of them. A
// blocked sibling cannot discard another worker's verified receipt.
func (s *execution) reconcilePending(ctx context.Context, delivery []Result) ([]Result, error) {
	var receipts []Result
	var missing []ID
	var unresolved error
	for i := range s.trace.Nodes {
		n := &s.trace.Nodes[i]
		if n.Status != Dispatched {
			continue
		}
		r, err := s.receipt(ctx, n)
		if err == nil {
			receipts = append(receipts, r)
			continue
		}
		if outcomeLost(err) {
			if n.CanRepeat() {
				missing = append(missing, n.ID)
				continue
			}
			err = ErrIndeterminate
		}
		if unresolved == nil {
			unresolved = fmt.Errorf("recover %s (invocation %d, attempt %d, agent %q): %w", n.Name, n.ID, n.Attempts, cmp.Or(n.Agent, "local"), err)
		}
	}
	if unresolved == nil {
		unresolved = ctx.Err()
	}
	if unresolved == nil {
		unresolved = s.checkResume(nil)
	}
	if unresolved == nil {
		receipts = slices.Grow(receipts, len(missing))
		for _, id := range missing {
			receipts = append(receipts, Result{Invocation: id, Attempt: s.trace.Nodes[id-1].Attempts, Failure: &Failure{lost: true}})
		}
	}
	if len(receipts) == 0 {
		return nil, unresolved
	}
	// A crash can leave a delivery at the tail with no continuation yet.
	// Journal the evidence before handing either group to orchestration.
	// Joined preserves this exact grouping on every subsequent replay.
	results, err := s.complete(ctx, receipts, len(delivery) != 0)
	if err != nil {
		return nil, err
	}
	if unresolved != nil {
		return nil, unresolved
	}
	return joinDelivery(delivery, results), nil
}
