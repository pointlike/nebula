package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/runs"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "nebula:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, logs io.Writer) error {
	if len(args) > 0 && args[0] == "ui" {
		return ui(ctx, args[1:], logs)
	}
	if len(args) > 0 && args[0] == "export" {
		return exportArtifact(ctx, args[1:], logs)
	}
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.SetOutput(logs)
	flags.Usage = func() {
		fmt.Fprintln(logs, "usage: nebula run [flags] pipeline.ts")
		fmt.Fprintln(logs, "       nebula resume --db PATH --id ID [flags] pipeline.ts")
		fmt.Fprintln(logs, "       nebula inspect --db PATH --id ID")
		fmt.Fprintln(logs, "       nebula ui [--db PATH] [--port PORT]")
		fmt.Fprintln(logs, "       nebula export --artifacts DIR DIGEST DEST")
		flags.PrintDefaults()
	}
	db := flags.String("db", "", "SQLite history file for named runs")
	id := flags.String("id", "", "unique run ID within the history file")
	jobs := flags.Int("jobs", 0, "maximum simultaneous steps (default: GOMAXPROCS, minimum 2)")
	input := flags.String("input", "null", "JSON pipeline input")
	file := flags.String("file", "", "grant readText access to one UTF-8 file (up to 1 MiB)")
	var build buildOptions
	flags.StringVar(&build.artifacts, "artifacts", "", "directory for immutable build snapshots and workspaces")
	flags.StringVar(&build.source, "source", "", "grant source access to a directory tree")
	flags.BoolVar(&build.allowExec, "allow-exec", false, "allow trusted pipelines to run host processes")
	flags.BoolVar(&build.noCache, "no-cache", false, "skip cache reads and writes for new build commands")
	timeout := flags.Duration("timeout", 30*time.Second, "execution timeout")
	if len(args) == 0 || (args[0] != "run" && args[0] != "resume" && args[0] != "inspect") {
		flags.Usage()
		return flag.ErrHelp
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	inspect := args[0] == "inspect"
	if (inspect && flags.NArg() != 0) || (!inspect && flags.NArg() != 1) {
		flags.Usage()
		return flag.ErrHelp
	}
	if *jobs < 0 {
		return fmt.Errorf("--jobs must be positive or zero for automatic sizing")
	}
	execution := engine.Run{ID: *id, Resume: args[0] == "resume", Parallelism: *jobs}
	var service runs.Service
	if *db != "" || *id != "" || args[0] != "run" {
		if *db == "" || *id == "" {
			return fmt.Errorf("provide both --db and --id for a named run")
		}
		store, err := history.Open(ctx, *db)
		if err != nil {
			return err
		}
		defer store.Close()
		service.Store = store
		if inspect {
			trace, err := service.Inspect(ctx, *id, false)
			if err != nil {
				return fmt.Errorf("run %q: %w", *id, err)
			}
			encoder := json.NewEncoder(out)
			encoder.SetIndent("", "  ")
			return encoder.Encode(trace)
		}
	}
	if *file != "" {
		path, err := filepath.Abs(*file)
		if err != nil {
			return err
		}
		*file = path
	}
	execution.Definition = "cli-v1:" + *file
	logs = &lockedWriter{out: logs}
	execution.Steps = registry(*file, logs)
	if err := build.configure(&execution, logs, flags.Arg(0)); err != nil {
		return err
	}
	source, err := os.ReadFile(flags.Arg(0))
	if err != nil {
		return err
	}
	program, err := orchestration.Compile(flags.Arg(0), string(source))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	if service.Store != nil {
		var flush func() error
		ctx, flush = service.Record(ctx, &execution)
		defer func() {
			if err := flush(); err != nil {
				fmt.Fprintln(logs, "monitor:", err)
			}
		}()
	}
	result, err := program.Execute(ctx, json.RawMessage(*input), execution)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, string(result))
	return err
}

func registry(file string, logs io.Writer) engine.Registry {
	steps := engine.Registry{
		"sha256": engine.Step(func(_ context.Context, text string) (string, error) {
			return fmt.Sprintf("%x", sha256.Sum256([]byte(text))), nil
		}),
		"lineCount": engine.Step(func(_ context.Context, text string) (int, error) {
			n := strings.Count(text, "\n")
			if text != "" && !strings.HasSuffix(text, "\n") {
				n++
			}
			return n, nil
		}),
		"log": engine.Step(func(ctx context.Context, message string) (any, error) {
			_, err := fmt.Fprintln(engine.LogWriter(ctx, "log", logs), message)
			return nil, err
		}),
	}
	if file != "" {
		// The host supplies the path. Pipeline input never selects a host file.
		steps["readText"] = engine.Step(func(_ context.Context, _ any) (string, error) {
			f, err := os.Open(file)
			if err != nil {
				return "", err
			}
			defer f.Close()
			const limit = 1 << 20
			data, err := io.ReadAll(io.LimitReader(f, limit+1))
			if err != nil {
				return "", err
			}
			if len(data) > limit || !utf8.Valid(data) {
				return "", fmt.Errorf("expected UTF-8 text up to 1 MiB")
			}
			return string(data), nil
		})
	}
	return steps
}
