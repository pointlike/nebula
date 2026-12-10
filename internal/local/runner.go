// Package local executes trusted host commands in private working directories.
package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"nebula/internal/artifact"
)

type Runner struct {
	Store   *artifact.Store
	TempDir string
	Logs    io.Writer
}

type Command struct {
	Input   *artifact.Ref     `json:"input"`
	Argv    []string          `json:"argv"`
	Env     map[string]string `json:"env,omitempty"`
	Outputs []string          `json:"outputs"`
	Cache   *CacheOptions     `json:"cache"`
}

func (spec Command) validate() error {
	if len(spec.Argv) == 0 || spec.Argv[0] == "" {
		return errors.New("exec requires a program in argv[0]")
	}
	if spec.Cache != nil && len(spec.Outputs) == 0 {
		return errors.New("caching requires declared outputs")
	}
	for key := range spec.Env {
		if key == "" || strings.Contains(key, "=") {
			return fmt.Errorf("invalid environment key %q", key)
		}
	}
	return artifact.Validate(spec.Outputs)
}

// Exec returns nil for a check with no declared outputs. Neither a workspace
// path nor the process's output stream becomes part of the pipeline history.
func (r Runner) Exec(ctx context.Context, spec Command) (*artifact.Ref, error) {
	if err := spec.validate(); err != nil {
		return nil, err
	}
	return r.execute(ctx, spec)
}

func (r Runner) execute(ctx context.Context, spec Command) (result *artifact.Ref, err error) {
	tmp, err := os.MkdirTemp(r.TempDir, "work-")
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, os.RemoveAll(tmp))
	}()
	work := filepath.Join(tmp, "workspace")
	if spec.Input == nil {
		err = os.Mkdir(work, 0700)
	} else if spec.Input.Kind != "tree" {
		return nil, fmt.Errorf("unsupported input artifact %q", spec.Input.Kind)
	} else {
		err = r.Store.Materialize(ctx, spec.Input.Digest, work)
	}
	if err != nil {
		return nil, err
	}
	if err := r.runProcess(ctx, spec, work, tmp); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%s: %w", spec.Argv[0], err)
	}
	if len(spec.Outputs) == 0 {
		return nil, nil
	}
	ref, err := r.Store.Snapshot(ctx, work, spec.Outputs)
	if err != nil {
		return nil, err
	}
	return &ref, nil
}

func (r Runner) runProcess(ctx context.Context, spec Command, work, tmp string) error {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tmp, "TMPDIR=" + tmp}
	for _, key := range slices.Sorted(maps.Keys(spec.Env)) {
		env = append(env, key+"="+spec.Env[key])
	}
	for delay := time.Millisecond; ; delay *= 2 {
		cmd := exec.CommandContext(ctx, spec.Argv[0], spec.Argv[1:]...)
		cmd.Dir, cmd.Env = work, env
		cmd.Stdout, cmd.Stderr = r.Logs, r.Logs
		cmd.WaitDelay = 2 * time.Second
		configureProcess(cmd)
		err := cmd.Start()
		if err == nil {
			return cmd.Wait()
		}
		// A parallel fork can briefly inherit a writable descriptor for a
		// freshly extracted executable. Retry only a refused start, never Wait.
		if !errors.Is(err, syscall.ETXTBSY) || delay > 8*time.Millisecond {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}
