package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"nebula/internal/history"
)

// Keep diagnostics local to the CLI. Replace only the recursive links;
// omitzero preserves [] for expanded leaves and omits unexpanded pages.
type treeNode struct {
	history.RunLink
	Waits    *runWaits  `json:"waits,omitempty"`
	Children []treeNode `json:"children,omitzero"`
}

// Bound both very wide fan-outs and deep chains. A next cursor continues
// siblings; an unexpanded hasChildren link can itself be inspected by ID.
func inspectTree(ctx context.Context, store *history.SQLite, id string, after int, out io.Writer) error {
	const maxDepth, pageSize = 8, 100
	remaining := 500
	var expand func(*treeNode, int, int) error
	expand = func(node *treeNode, depth, cursor int) error {
		if depth == maxDepth || remaining == 0 {
			return nil
		}
		link, err := store.Lineage(ctx, history.LineageQuery{
			ID: node.ID, After: cursor, Limit: min(pageSize, remaining), Artifacts: true,
		})
		if err != nil {
			return fmt.Errorf("run %q: %w", node.ID, err)
		}
		if depth > 0 {
			link.Invocation, link.Parent = node.Invocation, nil
		}
		node.RunLink = link
		node.Children = make([]treeNode, len(link.Children))
		remaining -= len(link.Children)
		for i, edge := range link.Children {
			child := &node.Children[i]
			child.RunLink = edge
			if child.HasChildren {
				if err := expand(child, depth+1, 0); err != nil {
					return err
				}
			}
		}
		return nil
	}
	root := treeNode{RunLink: history.RunLink{ID: id}}
	if err := expand(&root, 0, after); err != nil {
		return err
	}
	if err := inspectWaits(ctx, store, &root); err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(root)
}
