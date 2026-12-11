package engine

import (
	"context"
	"encoding/json"

	"nebula/internal/resource"
)

// Receipt is evidence for an existing authorization, never a new attempt.
type Receipt struct {
	Output    json.RawMessage
	Usage     *resource.Usage
	Failure   error
	Committed func()
}

type Reconcile func(context.Context, string, Node) (Receipt, error)

func (j *journal) reconcilePending(ctx context.Context) error {
	if j.reconcile == nil {
		return ErrIndeterminate
	}
	for _, n := range j.trace.Nodes {
		if n.Status != Dispatched {
			continue
		}
		if n.Agent == "" || n.Agent == "local" {
			return ErrIndeterminate
		}
		receipt, err := j.reconcile(ctx, j.id, n)
		if err != nil {
			return err
		}
		r := Result{Invocation: n.ID, Attempt: n.Attempts, Output: receipt.Output, Usage: receipt.Usage}
		if receipt.Failure != nil {
			r.Error = receipt.Failure.Error()
			r.Failure = classify(receipt.Failure)
		} else if !json.Valid(r.Output) {
			return ErrIndeterminate
		}
		if j.committed == nil {
			j.committed = make(map[ID]func())
		}
		j.committed[n.ID] = receipt.Committed
		j.receipts = append(j.receipts, r)
	}
	return nil
}
