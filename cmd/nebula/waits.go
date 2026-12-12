package main

import (
	"context"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
)

type runWaits struct {
	history.WaitState
	PendingChildren int    `json:"pendingChildren,omitempty"`
	Hint            string `json:"hint,omitempty"`
}

// Batch the nodes on this page, including leaves, but never follow parent,
// related-run or continuation links to get diagnostics.
func inspectWaits(ctx context.Context, store *history.SQLite, root *treeNode) error {
	statuses := make(map[string]string)
	var nodes []*treeNode
	var visit func(*treeNode)
	visit = func(n *treeNode) {
		if n.HasChildren && n.Lineage == nil {
			return // Depth or descendant limit: leave the continuation link compact.
		}
		switch n.Status {
		case engine.Waiting, "interrupted", "running":
			statuses[n.ID] = n.Status
			nodes = append(nodes, n)
		case "pending":
			n.Waits = &runWaits{Hint: "Child requested but not started. Check the owning run."}
		}
		for i := range n.Children {
			visit(&n.Children[i])
		}
	}
	visit(root)
	states, err := store.Waits(ctx, statuses)
	if err != nil {
		return err
	}
	now := time.Now().UnixMicro()
	for _, n := range nodes {
		w := &runWaits{WaitState: states[n.ID]}
		if n.Lineage != nil {
			w.PendingChildren = n.Total - n.Completed
		}
		switch n.Status {
		case "running":
			w.Hint = "For live coordinator placement, use nebula explain RUN."
		case "interrupted":
			w.Hint = "Heartbeat stale. Inspect this run without --tree for outstanding attempts before recovery."
			if a := w.Indeterminate; a != nil {
				w.Hint = "Dispatch has no recorded outcome. Check for effects before repeating work."
				if a.Agent != "" && a.Agent != "local" {
					w.Hint = "No recorded outcome. The coordinator checks remote agent receipts on startup."
				}
			}
		case engine.Waiting:
			deadlineDue := w.WakeAt > 0 && w.WakeAt <= now
			signalReady := len(w.Signals) > 0 && w.Signals[0].ReceivedAt > 0
			if w.ChildReady || deadlineDue || signalReady {
				w.Hint = "Wake due. Check the service and its grants, or resume the standalone root."
			}
		}
		n.Waits = w
	}
	return nil
}
