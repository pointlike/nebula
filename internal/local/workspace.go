package local

import (
	"context"
	"errors"
	"os"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/resource"
)

// Workspace binds handlers to one private working copy. The scheduler
// serializes operations within a scope; siblings never share this state.
func (r Runner) Workspace() *engine.Scope {
	var dir workdir
	var root os.FileInfo
	var source *artifact.Ref
	var initErr error
	ensure := func(ctx context.Context, input artifact.Ref, u *resource.Usage) error {
		start := time.Now()
		defer func() { u.SetupUs = time.Since(start).Microseconds() }()
		if source == nil {
			source = &input
			dir, initErr = r.materialize(ctx, source)
			if initErr == nil {
				root, initErr = os.Lstat(dir.work)
			}
		} else if input != *source {
			return errors.New("workspace input changed")
		} else if initErr == nil {
			// Don't follow a replacement root left by a previous command.
			current, err := os.Lstat(dir.work)
			if err != nil {
				return err
			}
			if !os.SameFile(root, current) {
				return errors.New("workspace root was replaced")
			}
		}
		return initErr
	}
	type command struct {
		Input artifact.Ref `json:"input"`
		Argv  []string     `json:"argv"`
	}
	type selection struct {
		Input artifact.Ref `json:"input"`
		Paths []string     `json:"paths"`
	}
	return &engine.Scope{
		Steps: engine.Registry{
			"workspace.exec": measured(func(ctx context.Context, cmd command, u *resource.Usage) (any, error) {
				spec := Command{Argv: cmd.Argv}
				if err := spec.validate(); err != nil {
					return nil, err
				}
				if err := ensure(ctx, cmd.Input, u); err != nil {
					return nil, err
				}
				return nil, r.runProcess(ctx, spec, dir, u)
			}),
			"workspace.snapshot": measured(func(ctx context.Context, sel selection, u *resource.Usage) (artifact.Ref, error) {
				if len(sel.Paths) == 0 {
					return artifact.Ref{}, errors.New("workspace snapshot requires at least one path")
				}
				if err := artifact.Validate(sel.Paths); err != nil {
					return artifact.Ref{}, err
				}
				if err := ensure(ctx, sel.Input, u); err != nil {
					return artifact.Ref{}, err
				}
				start := time.Now()
				ref, err := r.Store.Snapshot(ctx, dir.work, sel.Paths)
				u.ArtifactUs = time.Since(start).Microseconds()
				return ref, err
			}),
		},
		Close: func() error {
			if dir.tmp == "" {
				return nil
			}
			return dir.close()
		},
	}
}
