package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"nebula/internal/fleet"
	"nebula/internal/secrets"
)

func bindingCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	cmd := args[0]
	args = args[1:]
	switch cmd {
	case "provider", "resource", "secrets":
		if len(args) == 0 {
			return errors.New("expected provider check|test|inspect, resource check|inspect, or secrets list")
		}
		cmd += " " + args[0]
		switch cmd {
		case "provider check", "provider test":
			return providerCheck(ctx, args, out, logs)
		case "resource check":
			return checkBinding(ctx, args[1:], out, logs)
		case "provider inspect", "resource inspect", "secrets list":
			args = args[1:]
		default:
			return fmt.Errorf("unknown command %q", cmd)
		}
	}
	f := flag.NewFlagSet(cmd, flag.ContinueOnError)
	f.SetOutput(logs)
	asJSON := f.Bool("json", false, "write machine-readable JSON")
	server := f.String("server", defaultServer(), "coordinator URL")
	var req fleet.BindingRequest
	if cmd == "resource inspect" {
		f.Func("since", "historical demand window (default: 24h)", fleetValue(&req.Since))
		f.Func("agent", "simulate losing the binding here (repeatable; default: all matching agents)", func(id string) error {
			if id == "" {
				return errors.New("expected an agent ID")
			}
			req.Agents = append(req.Agents, id)
			return nil
		})
	}
	pos, err := parseArgs(f, args)
	if err != nil {
		return err
	}
	inspect := strings.HasSuffix(cmd, " inspect")
	if inspect && len(pos) != 1 || !inspect && len(pos) != 0 {
		return errors.New("usage: nebula providers | provider inspect ALIAS | resources | secrets list | resource inspect NAME [--agent ID] [--since 24h]")
	}
	if cmd == "resource inspect" {
		req.Name = pos[0]
		return previewBinding(ctx, *server, req, out, *asJSON)
	}
	c, err := fleetResponse[bindingCatalog](ctx, *server, "/api/bindings", nil)
	if err != nil {
		return err
	}
	if inspect {
		c.Providers = slices.DeleteFunc(c.Providers, func(p secrets.Info) bool { return p.Name != pos[0] })
		if len(c.Providers) == 0 {
			return errors.New("unknown provider")
		}
		c.Bindings = slices.DeleteFunc(c.Bindings, func(b bindingView) bool { return b.Provider != pos[0] })
	}
	if cmd == "secrets list" {
		c.Bindings = slices.DeleteFunc(c.Bindings, func(b bindingView) bool { return b.Type != "" })
	}
	if *asJSON {
		switch cmd {
		case "providers":
			return json.NewEncoder(out).Encode(c.Providers)
		case "provider inspect":
			return json.NewEncoder(out).Encode(c)
		default:
			return json.NewEncoder(out).Encode(c.Bindings)
		}
	}
	return c.write(out, cmd)
}

func (c bindingCatalog) write(out io.Writer, cmd string) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if cmd == "providers" || cmd == "provider inspect" {
		fmt.Fprintln(w, "ALIAS\tBUNDLE\tPROVIDER\tDIGEST")
		for _, p := range c.Providers {
			fmt.Fprintf(w, "%s\t%s@%s\t%s\t%s\n", p.Name, p.Extension, p.Version, p.Provider, p.Digest)
		}
		if cmd == "providers" {
			return w.Flush()
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "BINDING\tCONTRACT\tPROVIDER\tAVAILABLE ON")
	for _, b := range c.Bindings {
		kind := b.Type
		if kind == "" {
			kind = "secret"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", b.Name, kind, b.Provider, strings.Join(b.Available, ", "))
	}
	return w.Flush()
}

func previewBinding(ctx context.Context, server string, req fleet.BindingRequest, out io.Writer, asJSON bool) error {
	v, err := fleetResponse[fleet.BindingImpact](ctx, server, "/api/bindings/plan", req)
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(out).Encode(v)
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, v.Name)
	fmt.Fprintf(w, "Simulated binding removal (%s)\t%s\n", v.Since, strings.Join(v.Removed, ", "))
	fmt.Fprintf(w, "Observed pipelines\t%s\nNewly stalled\t%s\n", strings.Join(v.Pipelines, ", "), strings.Join(v.Stalled, ", "))
	if v.Baseline != nil && v.Projected != nil {
		fmt.Fprintf(w, "Completions\t%d → %d\nUnplaceable attempts\t%d → %d\n", v.Baseline.Completed, v.Projected.Completed, v.Baseline.Blocked, v.Projected.Blocked)
	}
	for _, warning := range v.Warnings {
		fmt.Fprintln(w, warning)
	}
	return w.Flush()
}

// Live checks are deliberately local and explicit: there is no remote
// endpoint that can cause a worker to resolve an arbitrary credential.
func checkBinding(ctx context.Context, args []string, out, logs io.Writer) error {
	f := flag.NewFlagSet("resource check", flag.ContinueOnError)
	f.SetOutput(logs)
	asJSON := f.Bool("json", false, "write machine-readable JSON")
	var g extensionGrants
	g.flag(f)
	pos, err := parseArgs(f, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || g.path == "" {
		return errors.New("usage: nebula resource check NAME --bindings FILE [--extension DIR]")
	}
	if err := g.load(io.Discard, false); err != nil {
		return err
	}
	if err := g.store.Test(ctx, pos[0]); err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(map[string]any{"name": pos[0], "ok": true})
	}
	_, err = fmt.Fprintf(out, "%s: OK\n", pos[0])
	return err
}
