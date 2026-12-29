package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/runs"
)

const rerunUsage = "nebula rerun SOURCE [--failed | --steps 2,3 [--only]] [--dry-run] [--json] [--id NEW] [--db PATH [grants] | --remote [--server URL]]"

func rerunCommand(ctx context.Context, args []string, out, logs io.Writer) (err error) {
	f := flag.NewFlagSet("rerun", flag.ContinueOnError)
	f.SetOutput(logs)
	f.Usage = func() {
		fmt.Fprintln(logs, "usage: "+rerunUsage)
		f.PrintDefaults()
	}
	var req rerunRequest
	output := runOutput{raw: out}
	output.flags(f)
	db := f.String("db", "runs.db", "SQLite history file")
	f.StringVar(&req.ID, "id", "", "new run ID (default: generated)")
	failed := f.Bool("failed", false, "rerun failed steps and their dependents")
	f.Func("steps", "comma-separated step invocation IDs to rerun with their dependents", func(value string) error {
		if len(req.Steps) != 0 {
			return errors.New("provide a single comma-separated list")
		}
		seen := make(map[engine.ID]bool)
		for part := range strings.SplitSeq(value, ",") {
			n, err := strconv.ParseUint(strings.TrimSpace(part), 10, strconv.IntSize-1)
			if err != nil || n == 0 || seen[engine.ID(n)] {
				return errors.New("expected distinct positive integer invocation IDs")
			}
			seen[engine.ID(n)] = true
			req.Steps = append(req.Steps, engine.ID(n))
		}
		return nil
	})
	f.BoolVar(&req.Only, "only", false, "run only the selected steps with their recorded inputs")
	f.BoolVar(&req.DryRun, "dry-run", false, "print the plan as JSON without creating a run")
	remote := f.Bool("remote", false, "request the rerun from the coordinator")
	server := f.String("server", defaultServer(), "coordinator URL")
	var host grants
	host.flags(f)
	pos, err := parseArgs(f, args)
	if err != nil {
		return err
	}
	output.ID = req.ID
	if output.asJSON {
		defer func() { err = output.writeJSON(err) }()
	}
	if len(pos) != 1 || !engine.ValidSignalText(pos[0]) || *db == "" {
		return errors.New("usage: " + rerunUsage)
	}
	req.Source = pos[0]
	if hasFlag(f, "id") && (!engine.ValidSignalText(req.ID) || req.ID == req.Source) {
		return errors.New("--id must be a new, nonblank run ID")
	}
	if engine.IsChildID(req.Source) || engine.IsChildID(req.ID) {
		return errors.New("child run IDs are reserved; rerun the owning parent instead")
	}
	switch {
	case *failed && len(req.Steps) != 0:
		return errors.New("--failed and --steps are mutually exclusive")
	case len(req.Steps) != 0:
		req.Mode = "selected"
	case req.Only:
		return errors.New("--only requires --steps")
	case *failed:
		req.Mode = "failed"
	default:
		req.Mode = "all"
	}
	if *remote {
		if hasFlag(f, "db") || host.requested() {
			return errors.New("remote reruns use the coordinator's database and host grants")
		}
		if req.DryRun {
			if err := client(ctx, *server, "/api/rerun", req, out); err != nil {
				return output.coordinatorFailure(err)
			}
			return nil
		}
		return output.remote(ctx, *server, "/api/rerun", req, true)
	}
	if hasFlag(f, "server") {
		return errors.New("--server requires --remote")
	}
	return rerunStandalone(ctx, req, *db, host, &output, logs)
}

func rerunStandalone(ctx context.Context, req rerunRequest, db string, host grants, out *runOutput, logs io.Writer) error {
	store, err := history.OpenExisting(ctx, db)
	if err != nil {
		return err
	}
	defer store.Close()
	logs = &lockedWriter{out: logs}
	if err := host.extensions.load(logs, false); err != nil {
		return err
	}
	// The snapshot grants no project directory, even for cache namespacing.
	host.journal, host.noCache = store, true
	var execution engine.Run
	if err := host.configureRun(&execution, logs, ""); err != nil {
		return err
	}
	// Plan against the same checked journal that supplies the private launch.
	// Only isolated diagnostics need the (potentially large) command inputs.
	load := store.Load
	if req.Only {
		load = store.LoadRerun
	}
	events, err := load(ctx, req.Source)
	if err != nil {
		return err
	}
	if len(events) == 0 {
		return fmt.Errorf("run %q: %w", req.Source, runs.ErrNotFound)
	}
	start := &events[0]
	var snapshot orchestration.Snapshot
	if json.Unmarshal(start.ResumeData, &snapshot) != nil || snapshot.Input == "" || snapshot.ChildDepth != 0 {
		return fmt.Errorf("run %q has no portable standalone snapshot", req.Source)
	}
	program, err := snapshot.Compile()
	if err != nil {
		return fmt.Errorf("run %q: %w", req.Source, err)
	}
	if program.Fingerprint(json.RawMessage(snapshot.Input), 0, execution.Definition) != start.Definition {
		return fmt.Errorf("%w: supply the original host grants for run %q", engine.ErrDiverged, req.Source)
	}
	// Verify grants before registering this database as an artifact owner.
	// The shared lock covers both verification and publication of reused refs.
	if req.DryRun {
		db = ""
	}
	release, err := host.acquireArtifacts(ctx, db, &execution)
	if err != nil {
		return err
	}
	defer release()
	plan, err := engine.PlanRerun(ctx, engine.Rerun{
		Source: req.Source, Mode: req.Mode, Steps: req.Steps, Only: req.Only,
	}, events, execution.Verify)
	if err != nil {
		return err
	}
	if req.DryRun {
		return json.NewEncoder(out.raw).Encode(plan)
	}
	if req.ID == "" {
		req.ID = newRunID()
		out.ID = req.ID
		fmt.Fprintln(logs, "run ID:", req.ID)
	}
	releaseRun, err := store.Claim(req.ID)
	if err != nil {
		return err
	}
	defer releaseRun()
	execution.ID, execution.Rerun = req.ID, &plan.Rerun
	execution.Private, execution.StartData = !snapshot.Previews, start.ResumeData
	ctx, flush := recordStandalone(ctx, runs.Service{Store: store}, &execution, logs)
	defer flush()
	return out.standalone(program.ResumePortable(ctx, snapshot, execution))
}
