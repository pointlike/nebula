package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"nebula/internal/admin"
	"nebula/internal/artifact"
	"nebula/internal/history"
	"nebula/internal/maintenance"
	"nebula/internal/postgres"
)

// Unversioned deployment files use v1. This is independent of the live
// configuration revision used by the administrative API.
type schemaVersion int

func (v *schemaVersion) UnmarshalJSON(data []byte) error {
	if string(data) != "1" {
		return errors.New("unsupported schemaVersion: expected 1")
	}
	*v = 1
	return nil
}

func readDeployment[T any](path string, dst *T) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := admin.DecodeDeployment(data, dst); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func readConfig(path string, cfg *serverConfig) error {
	if path == "" {
		return nil
	}
	if err := readDeployment(path, cfg); err != nil {
		return err
	}
	_, err := cfg.Retention.Policy()
	return err
}

func maintenanceCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	op := args[0]
	f := flag.NewFlagSet(op, flag.ContinueOnError)
	f.SetOutput(logs)
	var s maintenance.Service
	var configPath, age, s3Config string
	var apply, asJSON, shared bool
	if op == "storage" || op == "verify" || op == "prune" {
		f.StringVar(&s3Config, "s3-config", "", "include authoritative S3 objects with --postgres")
	}
	if op != "compact" && op != "backup" && op != "restore" {
		f.BoolVar(&shared, "postgres", false, "operate offline on NEBULA_POSTGRES_URL")
	}
	f.StringVar(&s.Path, "db", "runs.db", "SQLite history file")
	if op != "pin" && op != "unpin" && op != "compact" {
		f.StringVar(&s.Artifacts, "artifacts", "", "include the artifact store at DIR")
	}
	if op == "storage" || op == "prune" {
		f.StringVar(&configPath, "config", "", "JSON configuration containing retention rules")
		f.StringVar(&age, "older-than", "", "override the run retention age, e.g. 30d")
		f.BoolVar(&asJSON, "json", false, "print machine-readable output")
	}
	if op == "prune" {
		f.BoolVar(&apply, "apply", false, "apply retention (default: preview)")
	}
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if s.Path == "" {
		return errors.New("--db requires a path")
	}
	if s3Config != "" {
		if !shared {
			return errors.New("offline --s3-config requires --postgres")
		}
		cfg, err := loadS3(s3Config)
		if err != nil {
			return err
		}
		dir, err := os.MkdirTemp("", "nebula-verify-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		s.Remote, err = artifact.OpenS3(dir, *cfg)
		if err != nil {
			return err
		}
	}
	if shared {
		dsn := os.Getenv("NEBULA_POSTGRES_URL")
		if dsn == "" || hasFlag(f, "db") || s.Artifacts != "" {
			return errors.New("--postgres requires NEBULA_POSTGRES_URL without --db or --artifacts")
		}
		db, err := postgres.Open(ctx, dsn, "maintenance")
		if err != nil {
			return err
		}
		defer db.Close()
		start := time.Now()
		lease, err := db.Acquire(ctx)
		if err != nil {
			return err
		}
		if lease == nil {
			return errors.New("stop all coordinators before offline PostgreSQL maintenance")
		}
		s.Path = lease.Path
		t := leaderTerm{lease: lease}
		t.fresh(start)
		return t.withLease(ctx, logs, func(ctx context.Context) error {
			return maintain(ctx, op, s, f, configPath, age, apply, asJSON, out)
		})
	}
	return maintain(ctx, op, s, f, configPath, age, apply, asJSON, out)
}

func hasFlag(f *flag.FlagSet, name string) bool {
	found := false
	f.Visit(func(opt *flag.Flag) { found = found || opt.Name == name })
	return found
}

func maintain(ctx context.Context, op string, s maintenance.Service, f *flag.FlagSet, configPath, age string, apply, asJSON bool, out io.Writer) error {
	switch op {
	case "pin", "unpin":
		if f.NArg() != 1 || f.Arg(0) == "" {
			return fmt.Errorf("usage: nebula %s [--db PATH] RUN", op)
		}
		db, err := maintenance.Open(ctx, s.Path)
		if err != nil {
			return err
		}
		defer db.Close()
		return maintenance.Pin(ctx, db, f.Arg(0), op == "pin")
	case "backup", "restore":
		if f.NArg() != 1 || f.Arg(0) == "" {
			return fmt.Errorf("usage: nebula %s [--db PATH] [--artifacts DIR] BACKUP_FILE", op)
		}
		if op == "backup" {
			return maintenance.Backup(ctx, s.Path, s.Artifacts, f.Arg(0))
		}
		if err := maintenance.Restore(ctx, f.Arg(0), s.Path, s.Artifacts); err != nil {
			return err
		}
		return maintenance.RegisterStore(ctx, s.Path, s.Artifacts, true)
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected argument to %s: %q", op, f.Arg(0))
	}
	switch op {
	case "doctor", "verify":
		if err := maintenance.Check(ctx, s.Path, s.Artifacts, op == "verify"); err != nil {
			return err
		}
		if s.Remote != nil {
			if err := s.VerifyRemote(ctx); err != nil {
				return err
			}
		}
		fmt.Fprintln(out, op+": OK")
		return nil
	case "compact":
		return maintenance.Compact(ctx, s.Path)
	}
	var cfg serverConfig
	if err := readConfig(configPath, &cfg); err != nil {
		return err
	}
	s.Retention = cfg.Retention
	if age != "" {
		s.Retention.Runs = age
	}
	if op == "storage" {
		r, err := s.Inspect(ctx)
		if err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(out).Encode(r)
		}
		return printStorage(out, r)
	}
	disabled := !s.Retention.Enabled()
	if disabled && apply {
		return errors.New("prune requires --older-than or retention rules in --config")
	}
	r, err := s.Prune(ctx, apply)
	if err != nil {
		return err
	}
	if disabled {
		r.Notes = append(r.Notes, "Retention is off. Set --older-than or supply --config.")
	}
	if asJSON {
		return json.NewEncoder(out).Encode(r)
	}
	label := "Preview"
	if apply {
		label = "Pruned"
	}
	fmt.Fprintf(out, "%s: %d runs, %d log batches, %d previews, %d revisions, %d bundles\n",
		label, r.Runs, r.Logs, r.Previews, r.Revisions, r.Bundles)
	for _, row := range r.Files {
		fmt.Fprintf(out, "%s: %s\n", row.Name, formatSize(row.Reclaimable))
	}
	for _, note := range r.Notes {
		fmt.Fprintln(out, note)
	}
	return nil
}

func formatSize(n int64) string {
	for i, unit := range []string{"TiB", "GiB", "MiB", "KiB"} {
		scale := int64(1) << (10 * (4 - i))
		if n >= scale {
			return fmt.Sprintf("%.2f %s", float64(n)/float64(scale), unit)
		}
	}
	return fmt.Sprintf("%d B", n)
}

func printStorage(out io.Writer, r maintenance.Report) error {
	fmt.Fprintf(out, "Database %s (%s reusable)  WAL %s  Pinned runs %d\n\n",
		formatSize(r.DatabaseBytes), formatSize(r.FreeBytes), formatSize(r.WALBytes), r.Pins)
	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "Storage\tPayload\tReclaimable")
	for _, c := range r.Categories {
		fmt.Fprintf(w, "%s\t%s\t%s\n", c.Name, formatSize(c.Bytes), formatSize(c.Reclaimable))
	}
	if len(r.Pipelines) != 0 {
		fmt.Fprintln(w, "\nPipeline\tRuns\tDB payload")
		for _, row := range r.Pipelines {
			name := "Local runs"
			if row.Project != "" {
				name = row.Project + "/" + row.Pipeline
			}
			fmt.Fprintf(w, "%s\t%d\t%s\n", name, row.Runs, formatSize(row.Bytes))
		}
	}
	for _, note := range r.Notes {
		fmt.Fprintln(w, note)
	}
	return w.Flush()
}

func startStandaloneRetention(parent context.Context, store *history.Store, s maintenance.Service, logs io.Writer) (func(), error) {
	if !s.Retention.Enabled() {
		fmt.Fprintln(logs, "Standalone mode: automatic retention disabled")
		return func() {}, nil
	}
	// Keep the coordinator claim until the last pass stops. Otherwise a
	// coordinator could seed a managed policy after this check.
	release, err := store.Claim("")
	if err != nil {
		return nil, fmt.Errorf("standalone automatic retention requires exclusive coordinator ownership; omit retention to disable automatic cleanup: %w", err)
	}
	db, err := maintenance.Open(parent, s.Path)
	if err != nil {
		release()
		return nil, err
	}
	managed, err := admin.ManagedSQLite(parent, db)
	db.Close()
	if managed {
		err = errors.New("standalone serve cannot apply file retention to managed history; use --listen or --project for the saved policy, or omit retention to disable automatic cleanup")
	}
	if err != nil {
		release()
		return nil, err
	}
	fmt.Fprintln(logs, "Standalone mode: automatic retention from --config")
	stop := retentionLoop(parent, s, logs, func() maintenance.Settings { return s.Retention })
	return func() { stop(); release() }, nil
}

func (c *coordinator) currentRetention() maintenance.Settings {
	return maintenance.Settings(*c.management().Config.Retention)
}

// Inspect the current policy on every GET. The embedded Plan method continues
// to preview a complete replacement on a copy, independent of live settings.
type managedStorage struct {
	maintenance.Service
	c *coordinator
}

func (c *coordinator) storageReports(s maintenance.Service) managedStorage {
	return managedStorage{Service: s, c: c}
}

func (s managedStorage) Inspect(ctx context.Context) (maintenance.Report, error) {
	s.Retention = s.c.currentRetention()
	return s.Service.Inspect(ctx)
}

func (c *coordinator) startManagedRetention(ctx context.Context, s maintenance.Service, logs io.Writer) func() {
	return retentionLoop(ctx, s, logs, c.currentRetention)
}

// Snapshot the entire policy once per pass, even when initially disabled.
// A canceled pass can start over from committed batches next time.
func retentionLoop(parent context.Context, s maintenance.Service, logs io.Writer, settings func() maintenance.Settings) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTimer(0)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.Retention = settings()
				if !s.Retention.Enabled() {
					t.Reset(time.Hour)
					continue
				}
				r, err := s.Prune(ctx, true)
				if err != nil && ctx.Err() == nil {
					fmt.Fprintln(logs, "retention:", err)
				}
				for _, note := range r.Notes {
					fmt.Fprintln(logs, "retention:", note)
				}
				t.Reset(time.Hour)
			}
		}
	}()
	return func() { cancel(); <-done }
}
