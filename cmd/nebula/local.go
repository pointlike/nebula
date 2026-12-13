package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/local"
	"nebula/internal/maintenance"
	"nebula/internal/secrets"
)

type lockedWriter struct {
	mu  sync.Mutex
	out io.Writer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.out.Write(p)
}

type buildOptions struct {
	bindings         *secrets.Store
	journal          *history.Store
	remote           *artifact.S3Config
	objects          *artifact.Store
	source           string
	artifacts        string
	allowExec        bool
	noCache          bool
	containerRuntime string
	network          bool
	hostOverrides    []string
}

func (b buildOptions) configure(run *engine.Run, logs io.Writer, pipeline string) error {
	if err := b.validateGrants(); err != nil {
		return err
	}
	containers := b.containerRuntime != ""
	if !b.allowExec && !containers && b.source == "" {
		return nil
	}
	if b.artifacts == "" {
		return errors.New("--source, --allow-exec and --container-runtime require --artifacts DIR")
	}
	dir, err := filepath.Abs(b.artifacts)
	if err != nil {
		return err
	}
	if b.source != "" {
		b.source, err = filepath.Abs(b.source)
		if err != nil {
			return err
		}
		if rel, err := filepath.Rel(b.source, dir); err == nil && filepath.IsLocal(rel) {
			return errors.New("place --artifacts outside --source")
		}
	}
	store := b.objects
	if store == nil {
		store, err = artifact.Open(dir)
		if err != nil {
			return err
		}
	}
	if b.source != "" {
		run.Steps["snapshot"] = engine.Step(func(ctx context.Context, _ any) (artifact.Ref, error) {
			return store.Snapshot(ctx, b.source, []string{"."})
		})
	}
	if b.allowExec || containers {
		run.Container, run.Network, run.ContainerOnly = containers, b.network, !b.allowExec
		run.ResolveEnvironment = b.resolve
		runner := local.Runner{Store: store, TempDir: dir, Logs: logs, Bindings: b.bindings,
			Runtime: b.containerRuntime, Network: b.network, ContainerOnly: !b.allowExec}
		project, err := filepath.Abs(filepath.Dir(pipeline))
		if err != nil {
			return err
		}
		run.Steps["exec"] = runner.Handler(project, b.noCache)
		run.Scopes = map[string]func() *engine.Scope{"workspace": runner.Workspace}
	}
	if b.remote != nil {
		// Different replicas can have different cache paths and credentials.
		// Only the authoritative namespace is part of the execution grant.
		dir = store.Namespace()
	}
	run.Definition += fmt.Sprintf("\x00local-v1\x00%s\x00%s\x00%t", dir, b.source, b.allowExec)
	if containers || len(b.hostOverrides) != 0 {
		// Compatible runtimes are interchangeable. Pin the grants, including
		// explicit opt-outs from isolation, rather than a local executable.
		names := slices.Clone(b.hostOverrides)
		slices.Sort(names)
		run.Definition += fmt.Sprintf("\x00env-v1\x00%t\x00%t\x00%s", containers, b.network, strings.Join(names, ","))
	}
	run.Verify = func(ctx context.Context, handler string, output json.RawMessage) error {
		if handler != "exec" && handler != "snapshot" && handler != "workspace.snapshot" {
			return nil
		}
		var ref *artifact.Ref
		if err := json.Unmarshal(output, &ref); err != nil {
			return err
		}
		if ref == nil && handler == "exec" {
			return nil // A check with no outputs.
		}
		if ref == nil {
			return errors.New("expected a tree artifact")
		}
		return store.Verify(ctx, *ref)
	}
	if b.journal != nil {
		run.VerifyChild = func(ctx context.Context, id string, output json.RawMessage) error {
			refs, err := b.journal.ChildArtifacts(ctx, id, output)
			if err != nil {
				return err
			}
			for _, ref := range refs {
				if err := store.Verify(ctx, ref); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return nil
}

func exportArtifact(ctx context.Context, args []string, logs io.Writer) error {
	flags := flag.NewFlagSet("export", flag.ContinueOnError)
	flags.SetOutput(logs)
	dir := flags.String("artifacts", "", "artifact store directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *dir == "" || flags.NArg() != 2 {
		return errors.New("usage: nebula export --artifacts DIR DIGEST DEST")
	}
	store, err := artifact.Open(*dir)
	if err != nil {
		return err
	}
	return maintenance.WithStoreLock(*dir, false, func() error {
		return store.Materialize(ctx, flags.Arg(0), flags.Arg(1))
	})
}
