package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"

	"nebula/internal/admin"
)

// Manual edits use the same versioned, whole-resource write as the dashboard.
// Start from one read so omitted flags retain their values and concurrent
// changes are rejected by the coordinator instead of being overwritten.
func resourceCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	kind := args[0]
	c := adminCLI{out: out}
	const usage = "list | get NAME | create NAME [flags] | update NAME [flags] | archive NAME | unarchive NAME"
	f := c.flags(kind, usage, logs)
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	op := f.Arg(0)
	var description string
	var weight, maxRuns, maxAgents int
	switch op {
	case "list", "get", "describe", "archive", "unarchive":
	case "create", "update":
		f.StringVar(&description, "description", "", "resource description")
		if kind == "queue" {
			f.IntVar(&weight, "weight", 1, "relative scheduling weight")
			f.IntVar(&maxRuns, "max-concurrent-runs", 0, "concurrent run limit (0 = unlimited)")
		} else {
			f.IntVar(&maxAgents, "max-agents", 0, "agent limit (0 = unlimited)")
		}
	default:
		return fmt.Errorf("usage: nebula %s %s", kind, usage)
	}
	pos, err := parseArgs(f, f.Args()[1:])
	if err != nil {
		return err
	}
	var name string
	if op != "list" && len(pos) == 1 {
		name = pos[0]
	}
	if op == "list" && len(pos) != 0 || op != "list" && strings.TrimSpace(name) == "" {
		return fmt.Errorf("usage: nebula %s %s", kind, usage)
	}
	if op == "update" && !hasFlag(f, "description") && !hasFlag(f, "weight") && !hasFlag(f, "max-concurrent-runs") && !hasFlag(f, "max-agents") {
		return errors.New("specify at least one field to update")
	}
	if c.server == "" {
		c.server = defaultServer()
	}
	state, err := c.state(ctx, nil)
	if err != nil {
		return err
	}
	q, hasQueue := state.Config.Queues[name]
	p, hasPool := state.Config.Pools[name]
	exists := kind == "queue" && hasQueue || kind == "pool" && hasPool
	if op == "create" && exists {
		return fmt.Errorf("%s %q already exists", kind, name)
	}
	if op != "create" && op != "list" && !exists {
		return fmt.Errorf("unknown %s %q", kind, name)
	}
	switch op {
	case "list", "get", "describe":
		return c.printResources(state, kind, name)
	case "create", "update":
		if hasFlag(f, "description") {
			q.Description, p.Description = description, description
		}
		if op == "create" || hasFlag(f, "weight") {
			q.Weight = weight
		}
		if hasFlag(f, "max-concurrent-runs") {
			q.MaxConcurrentRuns = maxRuns
		}
		if hasFlag(f, "max-agents") {
			p.MaxAgents = maxAgents
		}
	case "archive", "unarchive":
		q.Archived, p.Archived = op == "archive", op == "archive"
	}
	var cfg admin.Config
	if kind == "queue" {
		cfg.Queues = map[string]admin.Queue{name: q}
	} else {
		cfg.Pools = map[string]admin.Pool{name: p}
	}
	if err := admin.Validate(cfg); err != nil {
		return err
	}
	state, err = c.state(ctx, map[string]any{"version": state.Version, "config": cfg})
	if err != nil {
		return err
	}
	return c.printResources(state, kind, name)
}

func (c adminCLI) printResources(state admin.State, kind, name string) error {
	type row struct {
		Name              string `json:"name"`
		Owner             string `json:"owner"`
		Description       string `json:"description,omitempty"`
		Weight            int    `json:"weight,omitempty"`
		MaxConcurrentRuns int    `json:"maxConcurrentRuns,omitempty"`
		MaxAgents         int    `json:"maxAgents,omitempty"`
		Archived          bool   `json:"archived"`
	}
	var names []string
	switch {
	case name != "":
		names = []string{name}
	case kind == "queue":
		names = slices.Sorted(maps.Keys(state.Config.Queues))
	default:
		names = slices.Sorted(maps.Keys(state.Config.Pools))
	}
	rows := make([]row, len(names))
	for i, id := range names {
		r := &rows[i]
		r.Name, r.Owner = id, state.Owners[kind+"s/"+id]
		if kind == "queue" {
			q := state.Config.Queues[id]
			r.Description, r.Archived, r.Weight, r.MaxConcurrentRuns = q.Description, q.Archived, q.Weight, q.MaxConcurrentRuns
		} else {
			p := state.Config.Pools[id]
			r.Description, r.Archived, r.MaxAgents = p.Description, p.Archived, p.MaxAgents
		}
	}
	if c.json {
		if name != "" {
			return json.NewEncoder(c.out).Encode(rows[0])
		}
		return json.NewEncoder(c.out).Encode(rows)
	}
	w := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	if kind == "queue" {
		fmt.Fprintln(w, "Queue\tWeight\tMax runs\tArchived\tOwner\tDescription")
	} else {
		fmt.Fprintln(w, "Pool\tMax agents\tArchived\tOwner\tDescription")
	}
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t", r.Name)
		if kind == "queue" {
			fmt.Fprintf(w, "%d\t", r.Weight)
		}
		limit := cmp.Or(r.MaxConcurrentRuns, r.MaxAgents)
		fmt.Fprintf(w, "%d\t%t\t%s\t%q\n", limit, r.Archived, cmp.Or(r.Owner, "manual"), r.Description)
	}
	return w.Flush()
}
