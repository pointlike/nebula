package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"nebula/internal/fleet"
	"nebula/internal/release"
)

type fleetCLI struct {
	server    string
	asJSON    bool
	out, logs io.Writer
}

func fleetCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	if len(args) == 0 {
		return flag.ErrHelp
	}
	group, args := args[0], args[1:]
	c := fleetCLI{out: out, logs: logs}
	f := flag.NewFlagSet(group, flag.ContinueOnError)
	f.SetOutput(logs)
	f.BoolVar(&c.asJSON, "json", false, "write machine-readable JSON")
	if group != "version" {
		f.Func("server", "coordinator URL", fleetValue(&c.server))
	}

	cmd := group
	usage := map[string]string{
		"agent":       "inspect AGENT",
		"agents":      "[--pool POOL] [--label LABEL] [--unhealthy]",
		"maintenance": "enter|exit (AGENT | selector) [--wait] | plan [flags]",
		"upgrade":     "check|plan [flags] | start (AGENT | selector) [flags] | status | advance|abort [--revision N]",
		"version":     "[--json]",
	}[group]
	if usage == "" {
		usage = "AGENT | --pool POOL | --label LABEL | --unhealthy"
	}
	f.Usage = func() {
		fmt.Fprintf(logs, "usage: nebula %s %s\n", group, usage)
		f.PrintDefaults()
	}
	switch group {
	case "agent", "maintenance", "upgrade":
		// Common options may also precede the subcommand.
		if err := f.Parse(args); err != nil {
			return err
		}
		if f.NArg() == 0 {
			return fmt.Errorf("usage: nebula %s %s", group, usage)
		}
		cmd, args = group+" "+f.Arg(0), f.Args()[1:]
	}

	var req fleet.Request
	var revision int64
	var manifest string
	var wait bool
	var timeout time.Duration
	switch cmd {
	case "version", "agent inspect", "upgrade status":
	case "upgrade advance", "upgrade abort":
		f.Int64Var(&revision, "revision", 0, "require this rollout revision (default: latest)")
	case "agents", "drain", "undrain", "quarantine", "unquarantine", "maintenance enter", "maintenance exit":
		fleetSelectorFlags(f, &req.Selector)
		if group == "maintenance" {
			f.BoolVar(&wait, "wait", false, "wait for the selected agents to finish the transition")
			f.DurationVar(&timeout, "timeout", 10*time.Minute, "time limit for --wait")
		}
	case "maintenance plan", "upgrade check", "upgrade plan", "upgrade start":
		req.Kind = group
		fleetSelectorFlags(f, &req.Selector)
		f.IntVar(&req.BatchSize, "batch-size", 0, "agents per batch (default: 1)")
		f.IntVar(&req.MinAvailable, "min-available", 0, "minimum available agents")
		f.Func("since", "forecast using this history window (maintenance default: 24h)", fleetValue(&req.Since))
		if group == "upgrade" {
			f.IntVar(&req.Canary, "canary", 0, "agents in the first batch (default: 1)")
			f.Func("version", "target build version", fleetValue(&req.Version))
			f.Func("manifest", "target build's 'nebula version --json' file", fleetValue(&manifest))
		}
	default:
		return fmt.Errorf("unknown fleet command %q", cmd)
	}

	pos, err := parseArgs(f, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 || len(pos) == 1 && strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("invalid arguments for %s", cmd)
	}
	if cmd == "version" {
		if len(pos) != 0 {
			return errors.New("usage: nebula version [--json]")
		}
		return c.print(release.Current())
	}
	if c.server == "" {
		c.server = defaultServer()
	}
	switch cmd {
	case "upgrade status", "upgrade advance", "upgrade abort":
		if len(pos) != 0 || hasFlag(f, "revision") && revision <= 0 {
			return fmt.Errorf("invalid arguments for %s", cmd)
		}
		return c.rollout(ctx, strings.TrimPrefix(cmd, "upgrade "), revision)
	case "agents", "agent inspect":
		if cmd == "agents" && len(pos) != 0 || cmd == "agent inspect" && len(pos) != 1 {
			return fmt.Errorf("usage: nebula %s %s", group, usage)
		}
	case "drain", "undrain":
		// A single-agent operator may have control access without fleet access.
		if len(pos) == 1 && req.Empty() && !c.asJSON {
			return control(ctx, []string{cmd, "--server", c.server, "--", pos[0]}, out, logs)
		}
	case "maintenance plan", "upgrade check", "upgrade plan", "upgrade start":
		req.IDs = pos
		if req.MinAvailable < 0 || hasFlag(f, "batch-size") && req.BatchSize <= 0 || hasFlag(f, "canary") && req.Canary <= 0 {
			return errors.New("expected positive --batch-size and --canary and nonnegative --min-available")
		}
		return c.plan(ctx, cmd, req, manifest)
	}

	if hasFlag(f, "timeout") && (!wait || timeout <= 0) {
		return errors.New("--timeout must be positive and used with --wait")
	}
	if wait {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req.IDs = pos
	return c.agents(ctx, cmd, req.Selector, wait)
}

func fleetValue(value *string) func(string) error {
	return func(s string) error {
		if *value != "" || strings.TrimSpace(s) == "" {
			return errors.New("expected a single nonempty value")
		}
		*value = s
		return nil
	}
}

func fleetSelectorFlags(f *flag.FlagSet, s *fleet.Selector) {
	f.Func("pool", "match this pool", fleetValue(&s.Pool))
	f.Func("label", "require this label (repeat to require all)", func(label string) error {
		if strings.TrimSpace(label) == "" {
			return errors.New("expected a nonempty label")
		}
		s.Labels = append(s.Labels, label)
		return nil
	})
	f.BoolVar(&s.Unhealthy, "unhealthy", false, "select only unhealthy agents")
}

func fleetResponse[T any](ctx context.Context, server, path string, body any) (T, error) {
	var value T
	r, err := coordinatorResponse(ctx, server, path, body)
	if err != nil {
		return value, err
	}
	defer r.Close()
	// A newer coordinator may add fields during a rolling upgrade. Only the
	// operator-supplied target manifest needs strict field checking.
	d := json.NewDecoder(r)
	dst := &value
	if err := d.Decode(&dst); err != nil {
		return value, err
	}
	if dst == nil || d.Decode(new(any)) != io.EOF {
		return value, fmt.Errorf("invalid coordinator response from %s", path)
	}
	return value, nil
}

const fleetSelectionRequired = "select an agent by ID, --pool, --label or --unhealthy"

func (c fleetCLI) view(ctx context.Context, sel fleet.Selector, body any) (fleet.View, error) {
	v, err := fleetResponse[fleet.View](ctx, c.server, "/api/fleet", body)
	if err == nil && !sel.Empty() {
		if body != nil {
			v.Agents, err = sel.Targets(v.Agents)
		} else {
			v.Agents, err = sel.Select(v.Agents)
		}
	}
	if v.Agents == nil {
		v.Agents = []fleet.Agent{}
	}
	return v, err
}

func (c fleetCLI) agents(ctx context.Context, cmd string, sel fleet.Selector, wait bool) error {
	var body any
	if cmd != "agents" && cmd != "agent inspect" {
		if sel.Empty() {
			return errors.New(fleetSelectionRequired)
		}
		// Freeze bulk wait targets before the mutation. The server verifies
		// every ID still matches the filters before applying the action.
		if wait && len(sel.IDs) == 0 {
			before, err := fleetResponse[fleet.View](ctx, c.server, "/api/fleet", nil)
			if err == nil {
				before.Agents, err = sel.Targets(before.Agents)
			}
			if err != nil {
				return err
			}
			if len(before.Agents) == 0 {
				return errors.New("no matching agents")
			}
			sel.IDs = make([]string, len(before.Agents))
			for i := range before.Agents {
				sel.IDs[i] = before.Agents[i].ID
			}
		}
		action := strings.TrimPrefix(cmd, "maintenance ")
		if action == "unquarantine" {
			action = "release"
		}
		body = fleet.Action{Action: action, Selector: sel}
		if len(sel.IDs) > 0 {
			sel = fleet.Selector{IDs: sel.IDs}
		}
	}
	v, err := c.view(ctx, sel, body)
	if err != nil {
		return err
	}
	if cmd == "agent inspect" {
		return c.print(v.Agents[0])
	}
	if wait {
		if err := c.wait(ctx, cmd, sel, &v); err != nil {
			return err
		}
	}
	return c.print(v)
}

func (c fleetCLI) wait(ctx context.Context, cmd string, selected fleet.Selector, v *fleet.View) error {
	last := make(map[string]string)
	for {
		done := true
		for i := range v.Agents {
			a := &v.Agents[i]
			// A separate quarantine or manual drain may outlive maintenance.
			if cmd == "maintenance enter" && a.State == "maintenance" ||
				cmd == "maintenance exit" && !a.Maintenance && a.State != "maintenance" {
				if _, reported := last[a.ID]; reported {
					fmt.Fprintf(c.logs, "%s: %s\n", a.ID, a.State)
					delete(last, a.ID)
				}
				continue
			}
			done = false
			status := fmt.Sprintf("%s: %s (%d running, %d pins, %d pending, %d receipts) %s", a.ID, a.State, a.Running, a.Pins, a.Pending, a.Receipts, fleetIssues(a))
			if last[a.ID] != status {
				fmt.Fprintln(c.logs, strings.TrimSpace(status))
				last[a.ID] = status
			}
		}
		if done {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", cmd, ctx.Err())
		case <-time.After(500 * time.Millisecond):
		}
		next, err := c.view(ctx, selected, nil)
		if err != nil {
			return err
		}
		*v = next
	}
}

func (c fleetCLI) plan(ctx context.Context, cmd string, req fleet.Request, manifest string) error {
	if req.Since != "" {
		if span, err := time.ParseDuration(req.Since); err != nil || span < time.Microsecond || span > 366*24*time.Hour {
			return errors.New("expected --since between 1us and 8784h, e.g. 24h")
		}
	}
	if manifest != "" {
		target, err := fleetManifest(manifest)
		if err != nil {
			return fmt.Errorf("--manifest %s: %w", manifest, err)
		}
		if req.Version != "" && req.Version != target.Version {
			return errors.New("--version does not match --manifest")
		}
		req.Target, req.Version = &target, target.Version
	}
	// With no target, the coordinator uses its own release. The CLI may
	// already be running a different build during a rolling upgrade.
	if cmd == "upgrade start" {
		if req.Empty() {
			return errors.New(fleetSelectionRequired)
		}
		if req.Target == nil && req.Version != "" {
			return errors.New("use --manifest to select a release or omit --version to target the coordinator build")
		}
		return c.sendRollout(ctx, fleet.Command{Action: "start", Request: req})
	}
	p, err := fleetResponse[fleet.Plan](ctx, c.server, "/api/fleet/plan", req)
	if err != nil {
		return err
	}
	if err := c.print(p); err != nil {
		return err
	}
	if cmd == "upgrade check" && (!p.Compatible || len(p.Blockers) != 0) {
		return errors.New("upgrade blocked; review the reported checks")
	}
	return nil
}

func fleetManifest(path string) (release.Manifest, error) {
	var target release.Manifest
	f, err := os.Open(path)
	if err != nil {
		return target, err
	}
	defer f.Close()
	r := &io.LimitedReader{R: f, N: (1 << 20) + 1}
	if err := decodeObject(r, &target); err != nil {
		return target, err
	}
	if r.N == 0 {
		return target, errors.New("manifest exceeds 1 MiB")
	}
	return target, target.Validate()
}

func (c fleetCLI) rollout(ctx context.Context, action string, revision int64) error {
	v, err := fleetResponse[fleet.View](ctx, c.server, "/api/fleet", nil)
	if err != nil {
		return err
	}
	if action == "status" {
		return c.print(v.Rollout)
	}
	if v.Rollout == nil || v.Rollout.Revision <= 0 || v.Rollout.Phase == "complete" || v.Rollout.Phase == "aborted" {
		return errors.New("no active rollout")
	}
	if revision != 0 && revision != v.Rollout.Revision {
		return fmt.Errorf("stale rollout revision %d (current: %d)", revision, v.Rollout.Revision)
	}
	return c.sendRollout(ctx, fleet.Command{Action: action, Revision: v.Rollout.Revision})
}

func (c fleetCLI) sendRollout(ctx context.Context, cmd fleet.Command) error {
	r, err := fleetResponse[fleet.Rollout](ctx, c.server, "/api/fleet/rollout", cmd)
	if err != nil {
		return err
	}
	return c.print(&r)
}

func (c fleetCLI) print(value any) error {
	if c.asJSON {
		return json.NewEncoder(c.out).Encode(value)
	}
	return printFleet(c.out, value)
}
