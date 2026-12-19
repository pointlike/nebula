package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/maintenance"
	"nebula/internal/orchestration"
	"nebula/internal/project"
	"nebula/internal/runs"
)

func serve(ctx context.Context, args []string, logs io.Writer) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(logs)
	path := flags.String("db", "runs.db", "SQLite history file")
	var options serverOptions
	options.flags(flags)
	timeout := flags.Duration("timeout", orchestration.DefaultTimeout, "maximum execution time per wake")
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
	logs = &lockedWriter{out: logs}
	if options.telemetry.jsonLogs {
		logs = diagnosticWriter{slog.New(slog.NewJSONHandler(logs, nil))}
	}
	if len(options.projects) > 0 && options.listen == "" {
		options.listen = "127.0.0.1:7331"
	}
	if err := options.validate(); err != nil {
		return err
	}
	if (len(host.extensions.dirs) != 0 || host.extensions.path != "") && options.noLocal && options.listen == "" {
		return errors.New("remote extensions require --listen or --project")
	}
	if err := host.extensions.load(logs, options.noLocal); err != nil {
		return err
	}
	if options.s3Config != "" {
		if host.artifacts == "" || options.listen == "" {
			return errors.New("--s3-config requires --listen and a private --artifacts cache")
		}
		var err error
		host.remote, err = loadS3(options.s3Config)
		if err != nil {
			return err
		}
	}
	if options.postgres {
		if hasFlag(flags, "db") || options.listen == "" || !project.ValidID(options.replica) || os.Getenv("NEBULA_TOKEN") == "" {
			return errors.New("--postgres requires --listen, --replica NAME and NEBULA_TOKEN; omit --db")
		}
		if !options.noLocal || host.file != "" || host.source != "" || len(options.projects) != 0 {
			return errors.New("--postgres requires --no-local-exec and portable submissions without --file, --source or --project")
		}
		cfg, err := config(options.configuration)
		if err != nil {
			return err
		}
		if cfg.Agents == nil {
			return errors.New("--postgres requires named agent credentials in --config (use agents: {} for no agents)")
		}
		if cfg.Retention.UnusedArtifacts != "" {
			return errors.New("shared storage does not support local unusedArtifacts retention")
		}
		return serveReplicas(ctx, options, host, *timeout, logs)
	}
	if options.replica != "" {
		return errors.New("--replica requires --postgres")
	}
	return serveStore(ctx, options, *path, host, *timeout, logs)
}

func serveStore(ctx context.Context, options serverOptions, path string, host grants, timeout time.Duration, logs io.Writer) error {
	store, err := history.Open(ctx, path)
	if err != nil {
		return err
	}
	defer store.Close()
	// A portable bundle does not reopen a project directory. Never use
	// the service's working directory as a project's cache namespace.
	host.noCache = true
	host.journal = store
	if host.remote != nil {
		host.objects, err = artifact.OpenS3(host.artifacts, *host.remote)
		if err != nil {
			return err
		}
	}
	var profile engine.Run
	if err := host.configureRun(&profile, logs, ""); err != nil {
		return err
	}
	owner := path
	if options.postgres || host.remote != nil {
		owner = "" // Shared objects must never be collected by SQLite maintenance.
	}
	if err := maintenance.RegisterStore(ctx, owner, host.artifacts, false); err != nil {
		return err
	}
	if options.postgres || host.remote != nil {
		bind, cancel := context.WithTimeout(ctx, 5*time.Second)
		if options.postgres {
			err = maintenance.RegisterArchive(bind, path, host.artifacts, host.objects)
		} else {
			err = maintenance.RegisterRemote(bind, path, host.objects)
		}
		cancel()
		if err != nil {
			return err
		}
	}
	if !options.postgres {
		fmt.Fprintf(logs, "Watching %s for waiting runs\n", path)
	}
	if options.listen != "" {
		return coordinate(ctx, options, store, path, host, profile, timeout, logs)
	}
	if options.telemetry.metrics || options.telemetry.endpoint != "" {
		return errors.New("metrics and OTLP export require --listen or --project")
	}
	var cfg serverConfig
	if err := readConfig(options.configuration, &cfg); err != nil {
		return err
	}
	stopRetention := startRetention(ctx, maintenance.Service{Path: path, Artifacts: host.artifacts, Retention: cfg.Retention}, logs)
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
				return resumeDue(ctx, store, wake, profile, timeout)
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

func resumeDue(ctx context.Context, store *history.Store, wake history.Wake, run engine.Run, timeout time.Duration) error {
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
func claimWake(ctx context.Context, store *history.Store, id string) (func(), error) {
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
