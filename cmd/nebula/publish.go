package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"path/filepath"
	"strings"
	"time"

	"nebula/internal/catalog"
	"nebula/internal/orchestration"
	"nebula/internal/project"
)

func publish(ctx context.Context, args []string, out, logs io.Writer) error {
	f := flag.NewFlagSet("publish", flag.ContinueOnError)
	f.SetOutput(logs)
	server := f.String("server", defaultServer(), "coordinator URL")
	name := f.String("project", "", "project name for a single entry")
	key := f.String("name", "", "pipeline key (defaults to the file stem)")
	root := f.String("module-root", "", "root for imports of a single entry")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() > 1 {
		return errors.New("usage: nebula publish [directory] | publish --project NAME [--name KEY] entry.ts")
	}
	var p project.Project
	path := f.Arg(0)
	if *name == "" {
		if *key != "" || *root != "" {
			return errors.New("--name and --module-root require --project")
		}
		if path == "" {
			path = "."
		}
		var err error
		p, err = project.Load(path)
		if err != nil {
			return err
		}
	} else {
		if *key == "" {
			*key = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		}
		if path == "" || !project.ValidID(*name) || !project.ValidID(*key) {
			return errors.New("expected a valid project, pipeline key and entry path")
		}
		s, err := orchestration.Capture(path, *root)
		if err != nil {
			return err
		}
		p = project.Project{Name: *name, Pipelines: map[string]orchestration.Snapshot{*key: s}}
	}
	return client(ctx, *server, "/api/publish", p, out)
}

func launchCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(logs)
	server := f.String("server", defaultServer(), "coordinator URL")
	if args[0] == "pipelines" {
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return errors.New("usage: nebula pipelines [--server URL]")
		}
		return client(ctx, *server, "/api/pipelines", nil, out)
	}
	var params catalog.Parameters
	f.StringVar(&params.Revision, "revision", "", "exact published revision")
	input := inputFlag(f)
	f.StringVar(&params.Priority, "priority", "", "override run priority")
	f.StringVar(&params.Queue, "queue", "", "override execution queue")
	f.IntVar(&params.Jobs, "jobs", 0, "parallelism limit")
	timeout := f.Duration("timeout", 0, "run timeout (capped by the coordinator)")
	f.BoolVar(&params.Previews, "previews", false, "store small diagnostic previews")
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	name, key, _ := strings.Cut(f.Arg(0), "/")
	if f.NArg() != 1 || !project.ValidID(name) || !project.ValidID(key) {
		return errors.New("usage: nebula launch [flags] PROJECT/PIPELINE")
	}
	if *timeout != 0 && *timeout < time.Millisecond {
		return errors.New("expected a timeout of at least 1ms")
	}
	params.TimeoutMs = timeout.Milliseconds()
	if *input != "" {
		params.Input = []byte(*input)
	}
	return client(ctx, *server, "/api/pipelines/"+name+"/"+key+"/run", params, out)
}
