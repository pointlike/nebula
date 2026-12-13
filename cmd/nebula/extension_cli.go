package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"nebula/internal/fleet"
)

func extensionCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	inspect := args[0] == "extension"
	if inspect {
		if len(args) < 2 {
			return errors.New("usage: nebula extension check|test DIR | inspect HANDLER")
		}
		switch args[1] {
		case "check", "test":
			return extensionCheck(ctx, args[1:], out, logs)
		case "inspect":
			args = args[1:]
		default:
			return fmt.Errorf("unknown extension command %q", args[1])
		}
	}
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(logs)
	asJSON := f.Bool("json", false, "write machine-readable JSON")
	server := f.String("server", defaultServer(), "coordinator URL")
	var req fleet.ExtensionRequest
	if inspect {
		f.Func("since", "historical demand window (default: 24h)", fleetValue(&req.Since))
		f.Func("agent", "simulate losing the bundle on this agent (repeatable; default: all providers)", func(id string) error {
			if id == "" {
				return errors.New("expected an agent ID")
			}
			req.Agents = append(req.Agents, id)
			return nil
		})
	}
	pos, err := parseArgs(f, args[1:])
	if err != nil {
		return err
	}
	if inspect && len(pos) != 1 || !inspect && len(pos) != 0 {
		return errors.New("usage: nebula extensions | extension inspect HANDLER [--agent ID] [--since 24h]")
	}
	if !inspect {
		list, err := fleetResponse[[]fleet.ExtensionInfo](ctx, *server, "/api/extensions", nil)
		if err != nil {
			return err
		}
		if *asJSON {
			return json.NewEncoder(out).Encode(list)
		}
		w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "HANDLER\tGRANTED BUNDLE\tAVAILABLE\tINSTALLED")
		for _, info := range list {
			grant := "—"
			if d := info.Expected; d != nil {
				grant = d.Name + "@" + d.Version
			}
			available := 0
			for _, p := range info.Providers {
				if p.State == "available" {
					available++
				}
			}
			fmt.Fprintf(w, "%s\t%s\t%d\t%d\n", info.Handler, grant, available, len(info.Providers))
		}
		return w.Flush()
	}
	req.Handler = pos[0]
	v, err := fleetResponse[fleet.ExtensionImpact](ctx, *server, "/api/extensions/plan", req)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(v)
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, v.Handler)
	if d := v.Expected; d != nil {
		fmt.Fprintf(w, "Grant\t%s@%s · protocol %d · %s\nHandlers\t%s\n", d.Name, d.Version, d.Protocol, d.Digest, strings.Join(d.Handlers, ", "))
	} else {
		fmt.Fprintln(w, "Grant\tNot granted by coordinator")
	}
	for _, p := range v.Providers {
		fmt.Fprintf(w, "%s\t%s · %s@%s · %s\n", p.Agent, p.State, p.Name, p.Version, p.Digest)
	}
	if len(v.Providers) == 0 {
		fmt.Fprintln(w, "No installed providers. Start an agent with the matching --extension DIR.")
	}
	fmt.Fprintf(w, "\nSimulated bundle removal (%s)\t%s\nObserved pipelines\t%s\nNewly stalled\t%s\n", v.Since, strings.Join(v.Removed, ", "), strings.Join(v.Pipelines, ", "), strings.Join(v.Stalled, ", "))
	if v.Baseline != nil && v.Projected != nil {
		fmt.Fprintf(w, "Completions\t%d → %d\nUnplaceable attempts\t%d → %d\n", v.Baseline.Completed, v.Projected.Completed, v.Baseline.Blocked, v.Projected.Blocked)
	}
	for _, warning := range v.Warnings {
		fmt.Fprintln(w, warning)
	}
	return w.Flush()
}
