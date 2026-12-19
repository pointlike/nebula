package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"nebula/internal/admin"
	"nebula/internal/orchestration"
)

type adminCLI struct {
	server string
	json   bool
	out    io.Writer
}

func (c *adminCLI) flags(group, usage string, logs io.Writer) *flag.FlagSet {
	f := flag.NewFlagSet(group, flag.ContinueOnError)
	f.SetOutput(logs)
	f.Usage = func() {
		fmt.Fprintf(logs, "usage: nebula %s %s\n", group, usage)
		f.PrintDefaults()
	}
	f.BoolVar(&c.json, "json", false, "write machine-readable JSON")
	f.Func("server", "coordinator URL", fleetValue(&c.server))
	return f
}

func adminCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	c := adminCLI{out: out}
	const usage = "check|validate|describe|plan|apply|export|history|status|list [FILE] [flags]"
	f := c.flags("admin", usage, logs)
	if err := f.Parse(args); err != nil {
		return err
	}
	op := f.Arg(0)
	var req admin.Request
	var output, format, key, since string
	var simulate bool
	switch op {
	case "check", "validate", "describe", "status", "list":
	case "history":
		f.Func("key", "filter by resource key", fleetValue(&key))
	case "export":
		f.Func("format", "ts (default), js or json", fleetValue(&format))
		f.Func("out", "write a new configuration file", fleetValue(&output))
	case "plan", "apply":
		f.Func("owner", "manifest owner (default: file name)", fleetValue(&req.Owner))
		f.BoolVar(&req.Adopt, "adopt", false, "explicitly take ownership of manual resources")
		f.Func("remove", "remove a project policy or grant by key (repeatable)", func(value string) error {
			if strings.TrimSpace(value) == "" {
				return errors.New("expected a resource key")
			}
			req.Remove = append(req.Remove, value)
			return nil
		})
		if op == "plan" {
			f.Func("out", "write a new JSON plan file for review", fleetValue(&output))
			f.BoolVar(&simulate, "simulate", false, "replay historical runs under proposed scheduling policies")
			f.Func("since", "simulation history window, e.g. 7d (default: 24h)", fleetValue(&since))
		}
	default:
		return errors.New("usage: nebula admin " + usage)
	}
	pos, err := parseArgs(f, f.Args()[1:])
	if err != nil {
		return err
	}
	if len(pos) > 1 || slices.Contains(pos, "") {
		return fmt.Errorf("invalid arguments for admin %s", op)
	}
	var arg string
	if len(pos) == 1 {
		arg = pos[0]
	}
	if op == "check" || op == "validate" || op == "describe" {
		return c.inspect(ctx, op, cmp.Or(arg, "nebula.admin.ts"))
	}
	if c.server == "" {
		c.server = defaultServer()
	}
	switch op {
	case "history":
		if arg != "" && key != "" {
			return errors.New("expected a single resource key")
		}
		return c.history(ctx, cmp.Or(key, arg))
	case "status", "list", "export":
		if arg != "" {
			return fmt.Errorf("unexpected argument for admin %s", op)
		}
		if op == "export" {
			if c.json && format != "" && format != "json" {
				return errors.New("--json conflicts with --format " + format)
			}
			if c.json {
				format = "json"
			}
			return c.export(ctx, output, cmp.Or(format, "ts"))
		}
		state, err := c.state(ctx, nil)
		if err != nil {
			return err
		}
		if c.json {
			return json.NewEncoder(out).Encode(state)
		}
		fmt.Fprintf(out, "Configuration version %d\n", state.Version)
		return printAdminConfig(out, state.Config, state.Owners)
	}

	if since != "" && !simulate {
		return errors.New("--since requires --simulate")
	}
	if adminModule(output) || simulate && output == "-" {
		return errors.New("use --out FILE with a JSON file for the saved plan")
	}
	var raw json.RawMessage
	if arg == "" && len(req.Remove) > 0 {
		if req.Owner == "" {
			return errors.New("--remove without a manifest requires --owner")
		}
	} else {
		file := cmp.Or(arg, "nebula.admin.ts")
		req.Config, raw, err = adminInput(ctx, file, op == "apply")
		if err != nil {
			return err
		}
		if raw != nil && (hasFlag(f, "adopt") || req.Owner != "" || len(req.Remove) > 0) {
			return errors.New("cannot override --adopt, --owner or --remove on a saved plan")
		}
		req.Owner = cmp.Or(req.Owner, filepath.Base(file))
	}
	if raw == nil {
		raw, err = fleetResponse[json.RawMessage](ctx, c.server, "/api/admin/plan", req)
		if err != nil {
			return err
		}
	}
	// The coordinator verifies the digest, version and ownership. Never
	// reconstruct a reviewed request from its changes or re-plan on conflict.
	var plan admin.Plan
	if err := decodeObject(bytes.NewReader(raw), &plan); err != nil {
		return fmt.Errorf("invalid admin plan: %w", err)
	}
	if plan.Digest == "" {
		return errors.New("missing admin plan digest")
	}
	if op == "apply" {
		if c.json {
			return client(ctx, c.server, "/api/admin/apply", raw, out)
		}
		state, err := fleetResponse[admin.State](ctx, c.server, "/api/admin/apply", raw)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Applied %d changes · configuration version %d\n", len(plan.Changes), state.Version)
		return err
	}
	var replay *adminReplay
	if simulate {
		replay, err = c.replay(ctx, cmp.Or(since, "24h"), plan.Request.Config)
		if err != nil {
			return fmt.Errorf("simulate plan: %w", err)
		}
	}
	return c.printPlan(raw, plan, replay, output)
}

func (c adminCLI) inspect(ctx context.Context, op, file string) error {
	cfg, _, err := adminInput(ctx, file, false)
	if op == "describe" {
		if err != nil {
			return err
		}
		if c.json {
			return json.NewEncoder(c.out).Encode(cfg)
		}
		return printAdminConfig(c.out, cfg, nil)
	}
	if c.json {
		result := map[string]any{"valid": err == nil}
		if err != nil {
			result["error"] = err.Error()
		}
		return errors.Join(err, json.NewEncoder(c.out).Encode(result))
	}
	if err == nil {
		_, err = fmt.Fprintln(c.out, file+": valid")
	}
	return err
}

func printAdminConfig(out io.Writer, cfg admin.Config, owners map[string]string) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if owners == nil {
		fmt.Fprintln(w, "Resource\tConfiguration")
	} else {
		fmt.Fprintln(w, "Resource\tOwner\tConfiguration")
	}
	row := func(key string, value any) {
		fmt.Fprint(w, key, "\t")
		if owners != nil {
			fmt.Fprint(w, cmp.Or(owners[key], "manual"), "\t")
		}
		if value == nil { // the grant key is the full declaration
			fmt.Fprintln(w)
			return
		}
		json.NewEncoder(w).Encode(value)
	}
	for _, id := range slices.Sorted(maps.Keys(cfg.Queues)) {
		row("queues/"+id, cfg.Queues[id])
	}
	for _, id := range slices.Sorted(maps.Keys(cfg.Pools)) {
		row("pools/"+id, cfg.Pools[id])
	}
	for _, id := range slices.Sorted(maps.Keys(cfg.Projects)) {
		row("projects/"+id, cfg.Projects[id])
	}
	for _, grant := range cfg.Grants {
		row(admin.GrantKey(grant), nil)
	}
	if cfg.Settings != nil {
		row("settings", cfg.Settings)
	}
	if cfg.Retention != nil {
		row("retention", cfg.Retention)
	}
	return w.Flush()
}

// A manual update replaces a whole resource. Reject unknown fields rather
// than silently dropping a newer coordinator's settings on update or export.
func (c adminCLI) state(ctx context.Context, body any) (admin.State, error) {
	var state admin.State
	r, err := coordinatorResponse(ctx, c.server, "/api/admin", body)
	if err != nil {
		return state, err
	}
	defer r.Close()
	err = decodeObject(r, &state)
	return state, err
}

func adminModule(file string) bool {
	ext := filepath.Ext(file)
	return ext == ".ts" || ext == ".js"
}

// Only source modules are executable. A plan or JSON export is read once
// as data; a malformed plan never falls back to module evaluation.
func adminInput(ctx context.Context, file string, apply bool) (admin.Config, json.RawMessage, error) {
	var cfg admin.Config
	var err error
	if adminModule(file) {
		cfg, err = orchestration.EvaluateAdmin(ctx, file)
	} else {
		f, err := os.Open(file)
		if err != nil {
			return cfg, nil, err
		}
		defer f.Close()
		const limit = 16 << 20
		data, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err != nil {
			return cfg, nil, err
		}
		if len(data) > limit {
			return cfg, nil, errors.New("admin JSON exceeds 16 MiB")
		}
		if apply {
			var header struct{ Request json.RawMessage }
			if err := json.Unmarshal(data, &header); err != nil {
				return cfg, nil, fmt.Errorf("%s: %w", file, err)
			}
			if header.Request != nil {
				return cfg, data, nil
			}
		}
		if err := decodeObject(bytes.NewReader(data), &cfg); err != nil {
			return cfg, nil, fmt.Errorf("%s: %w", file, err)
		}
	}
	if err == nil {
		err = admin.Validate(cfg)
	}
	return cfg, nil, err
}

func (c adminCLI) export(ctx context.Context, path, format string) error {
	if format != "ts" && format != "js" && format != "json" {
		return errors.New("expected --format ts, js or json")
	}
	state, err := c.state(ctx, nil)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(state.Config, "", "  ")
	if err != nil {
		return err
	}
	if format != "json" {
		const prefix = "import { defineAdmin } from \"@nebula/sdk/admin\"\n\nexport default defineAdmin("
		data = append(append([]byte(prefix), data...), ')')
	}
	return writeAdminOutput(c.out, path, append(data, '\n'))
}

func writeAdminOutput(out io.Writer, path string, data []byte) error {
	if path == "" || path == "-" {
		_, err := out.Write(data)
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(path)
	}
	return err
}

func (c adminCLI) printPlan(raw json.RawMessage, p admin.Plan, replay *adminReplay, output string) error {
	if output != "" {
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, raw, "", "  "); err != nil {
			return err
		}
		pretty.WriteByte('\n')
		if err := writeAdminOutput(c.out, output, pretty.Bytes()); err != nil || output == "-" {
			return err
		}
	}
	if c.json {
		if replay != nil {
			return json.NewEncoder(c.out).Encode(map[string]any{"plan": raw, "simulation": replay})
		}
		return json.NewEncoder(c.out).Encode(raw)
	}
	w := bufio.NewWriter(c.out)
	fmt.Fprintf(w, "Configuration version %d · owner %s · digest %s\n", p.Version, p.Request.Owner, p.Digest)
	if len(p.Changes) == 0 {
		fmt.Fprintln(w, "No changes.")
	}
	printAdminChanges(w, p.Changes)
	if replay != nil {
		if err := replay.print(w); err != nil {
			return err
		}
	}
	return w.Flush()
}

func printAdminChanges(w io.Writer, changes []admin.Change) {
	for _, d := range changes {
		fmt.Fprintf(w, "%s %s\n", d.Action, d.Key)
		if len(d.Before) > 0 {
			fmt.Fprintf(w, "  - %s\n", d.Before)
		}
		if len(d.After) > 0 {
			fmt.Fprintf(w, "  + %s\n", d.After)
		}
	}
}

func (c adminCLI) history(ctx context.Context, key string) error {
	path := "/api/admin/history"
	if key != "" {
		path += "?key=" + url.QueryEscape(key)
	}
	if c.json {
		return client(ctx, c.server, path, nil, c.out)
	}
	history, err := fleetResponse[[]admin.Entry](ctx, c.server, path, nil)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(c.out)
	if len(history) == 0 {
		fmt.Fprintln(w, "No configuration history.")
	}
	for _, event := range history {
		fmt.Fprintf(w, "Version %d · %s · %s · %s\n", event.Version, fleetTime(event.At), event.Actor, cmp.Or(event.Owner, "manual"))
		printAdminChanges(w, event.Changes)
	}
	return w.Flush()
}
