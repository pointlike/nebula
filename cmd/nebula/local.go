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
	allowRead        string
	artifacts        string
	allowExec        bool
	noCache          bool
	containerRuntime string
	network          bool
	hostOverrides    []string
}

// Check the same paths for check and run without opening either directory.
// Replay can use a verified artifact after the original directory is gone.
func (b *buildOptions) resolveBuildPaths() error {
	if b.artifacts == "" {
		return nil
	}
	var err error
	b.artifacts, err = filepath.Abs(b.artifacts)
	if err != nil || b.allowRead == "" {
		return err
	}
	b.allowRead, err = filepath.Abs(b.allowRead)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(b.allowRead, b.artifacts); err == nil && filepath.IsLocal(rel) {
		return errors.New("place --artifacts outside --allow-read")
	}
	return nil
}

func (b buildOptions) configure(run *engine.Run, logs io.Writer, pipeline string) error {
	if err := b.validateGrants(); err != nil {
		return err
	}
	containers := b.containerRuntime != ""
	if !b.allowExec && !containers && b.allowRead == "" {
		return nil
	}
	if b.artifacts == "" {
		return errors.New("--allow-read, --allow-exec and --container-runtime require --artifacts DIR")
	}
	if err := b.resolveBuildPaths(); err != nil {
		return err
	}
	dir := b.artifacts
	store := b.objects
	if store == nil {
		var err error
		store, err = artifact.Open(dir)
		if err != nil {
			return err
		}
	}
	if b.allowRead != "" {
		run.Steps["snapshot"] = engine.Step(func(ctx context.Context, path string) (artifact.Ref, error) {
			ref, err := store.SnapshotDir(ctx, b.allowRead, path)
			if errors.Is(err, artifact.ErrInvalidSnapshotPath) {
				err = engine.InvalidInput(err)
			}
			return ref, err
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
	run.Definition += fmt.Sprintf("\x00local-v1\x00%s\x00%s\x00%t", dir, b.allowRead, b.allowExec)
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
