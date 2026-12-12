package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/maintenance"
	"nebula/internal/orchestration"
	"nebula/internal/runs"
)

func serve(ctx context.Context, args []string, logs io.Writer) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(logs)
	path := flags.String("db", "runs.db", "SQLite history file")
	var options serverOptions
	options.flags(flags)
	timeout := flags.Duration("timeout", 30*time.Second, "maximum execution time per wake")
	var host grants
	host.flags(flags)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *path == "" || *timeout <= 0 {
		return errors.New("usage: nebula serve [--db PATH] [--timeout DURATION] [grants]")
	}
	if options.telemetry.application && !options.telemetry.metrics && options.telemetry.endpoint == "" {
		return errors.New("--export-app-metrics requires --metrics or --otlp")
	}
	if options.telemetry.propagate && options.telemetry.endpoint == "" {
		return errors.New("--trace-context requires --otlp")
	}
	store, err := history.Open(ctx, *path)
	if err != nil {
		return err
	}
	defer store.Close()
	logs = &lockedWriter{out: logs}
	if options.telemetry.jsonLogs {
		logs = diagnosticWriter{slog.New(slog.NewJSONHandler(logs, nil))}
	}
	// A portable bundle does not reopen a project directory. Never use
	// the service's working directory as a project's cache namespace.
	host.noCache = true
	host.journal = store
	var profile engine.Run
	if err := host.configureRun(&profile, logs, ""); err != nil {
		return err
	}
	if err := maintenance.RegisterStore(ctx, *path, host.artifacts, false); err != nil {
		return err
	}
	fmt.Fprintf(logs, "Watching %s for waiting runs\n", *path)
	if len(options.projects) > 0 && options.listen == "" {
		options.listen = "127.0.0.1:7331"
	}
	if options.listen != "" {
		return coordinate(ctx, options, store, *path, host, profile, *timeout, logs)
	}
	if options.telemetry.metrics || options.telemetry.endpoint != "" {
		return errors.New("metrics and OTLP export require --listen or --project")
	}
	var cfg serverConfig
	if err := readConfig(options.configuration, &cfg); err != nil {
		return err
	}
	stopRetention := startRetention(ctx, maintenance.Service{Path: *path, Artifacts: host.artifacts, Retention: cfg.Retention}, logs)
	defer stopRetention()
	for ctx.Err() == nil {
		wake, err := store.NextWake(ctx, profile.ResumeKey)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if wake.Metadata != nil {
			err := maintenance.WithStoreLock(host.artifacts, false, func() error {
				return resumeDue(ctx, store, wake, profile, *timeout)
			})
			if ctx.Err() != nil {
				return nil
			}
			var waiting *engine.WaitingError
			switch {
			case errors.As(err, &waiting), errors.Is(err, engine.ErrConflict), errors.Is(err, engine.ErrCanceled):
				// A concurrent owner may have changed the prefix. This is a
				// no-op unless a stale index entry still has this exact version.
				if err := store.Snooze(ctx, wake, time.Now().Add(time.Second)); err != nil {
					return err
				}
			case err != nil:
				fmt.Fprintf(logs, "run %q: %v\n", wake.ID, err)
				if err := store.Snooze(ctx, wake, time.Now().Add(time.Minute)); err != nil {
					return err
				}
			default:
				fmt.Fprintf(logs, "run %q finished\n", wake.ID)
			}
			continue
		}
		// Sleep until the next deadline, periodically checking for earlier
		// deadlines committed by other processes. No VM remains resident.
		delay := time.Second
		if wake.Ready != 0 {
			delay = min(delay, time.Until(time.UnixMicro(wake.Ready)))
		}
		alarm := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			alarm.Stop()
		case <-alarm.C:
		}
	}
	return nil
}

func resumeDue(ctx context.Context, store *history.SQLite, wake history.Wake, run engine.Run, timeout time.Duration) error {
	if wake.Version <= 0 {
		return errors.New("invalid wake-up version")
	}
	release, err := claimWake(ctx, store, wake.ID)
	if err != nil {
		return err
	}
	defer release()
	var snapshot orchestration.Snapshot
	if err := json.Unmarshal(wake.Metadata, &snapshot); err != nil {
		return err
	}
	p, err := snapshot.Compile()
	if err != nil {
		return err
	}

	// Use a copy of the service's configured handlers. Execute checks the
	// pinned definition (including grants) before evaluating the module.
	run.ID, run.Resume, run.ExpectedVersion = wake.ID, true, wake.Version
	run.Parallelism = min(snapshot.Jobs, max(2, runtime.GOMAXPROCS(0)))
	run.Private = !snapshot.Previews
	ctx, cancel := context.WithTimeout(ctx, min(snapshot.Timeout, timeout))
	defer cancel()
	ctx, flush := (runs.Service{Store: store}).Record(ctx, &run)
	_, err = p.ResumePortable(ctx, snapshot, run)
	return errors.Join(err, flush())
}

// A manual resume owns the whole standalone tree. A child wake must exclude
// that owner and sibling wakes as well as a competing owner of the child.
func claimWake(ctx context.Context, store *history.SQLite, id string) (func(), error) {
	if !engine.IsChildID(id) {
		return store.Claim(id)
	}
	parents, err := store.Ancestors(ctx, id)
	if err != nil {
		return nil, err
	}
	releaseRoot, err := store.Claim(parents[len(parents)-1])
	if err != nil {
		return nil, err
	}
	release, err := store.Claim(id)
	if err != nil {
		releaseRoot()
		return nil, err
	}
	return func() { release(); releaseRoot() }, nil
}
