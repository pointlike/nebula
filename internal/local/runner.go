// Package local executes trusted host commands in private working directories.
package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	Env     map[string]string `json:"env"`
	Outputs []string          `json:"outputs"`
}

// Exec returns nil for a check with no declared outputs. Neither a workspace
// path nor the process's output stream becomes part of the pipeline history.
func (r Runner) Exec(ctx context.Context, spec Command) (result *artifact.Ref, err error) {
	if len(spec.Argv) == 0 || spec.Argv[0] == "" {
		return nil, errors.New("exec requires a program in argv[0]")
	}
	if err := artifact.Validate(spec.Outputs); err != nil {
		return nil, err
	}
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
	cmd := exec.CommandContext(ctx, spec.Argv[0], spec.Argv[1:]...)
	cmd.Dir = work
	cmd.Stdout, cmd.Stderr = r.Logs, r.Logs
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tmp, "TMPDIR=" + tmp}
	for key, value := range spec.Env {
		if key == "" || strings.Contains(key, "=") {
			return nil, fmt.Errorf("invalid environment key %q", key)
		}
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.WaitDelay = 2 * time.Second
	configureProcess(cmd)
	if err := cmd.Run(); err != nil {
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
