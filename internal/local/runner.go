// Package local executes trusted host commands in private working directories.
package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/resource"
)

type Runner struct {
	Store   *artifact.Store
	TempDir string
	Logs    io.Writer
}

// A workspace spans commands. Bind each command's streams at execution time,
// rather than retaining the first attempt's transport in the workspace.
type streamsKey struct{}
type streams struct{ stdout, stderr io.Writer }

func WithStreams(ctx context.Context, stdout, stderr io.Writer) context.Context {
	return context.WithValue(ctx, streamsKey{}, streams{stdout, stderr})
}

type Command struct {
	Input   *artifact.Ref     `json:"input"`
	Argv    []string          `json:"argv"`
	Env     map[string]string `json:"env,omitempty"`
	Outputs []string          `json:"outputs"`
	Cache   *CacheOptions     `json:"cache"`
}

const idempotencyEnv = "NEBULA_IDEMPOTENCY_KEY"

func (spec Command) validate() error {
	if len(spec.Argv) == 0 || spec.Argv[0] == "" {
		return errors.New("exec requires a program in argv[0]")
	}
	if spec.Cache != nil && len(spec.Outputs) == 0 {
		return errors.New("caching requires declared outputs")
	}
	for key := range spec.Env {
		if key == idempotencyEnv || runtime.GOOS == "windows" && strings.EqualFold(key, idempotencyEnv) {
			return fmt.Errorf("%s is reserved by Nebula", idempotencyEnv)
		}
		if key == "" || strings.Contains(key, "=") {
			return fmt.Errorf("invalid environment key %q", key)
		}
	}
	return artifact.Validate(spec.Outputs)
}

// Exec returns nil for a check with no declared outputs.
func (r Runner) Exec(ctx context.Context, spec Command) (*artifact.Ref, error) {
	if err := spec.validate(); err != nil {
		return nil, err
	}
	return r.execute(ctx, spec, &resource.Usage{})
}

func (r Runner) execute(ctx context.Context, spec Command, u *resource.Usage) (result *artifact.Ref, err error) {
	start := time.Now()
	dir, err := r.materialize(ctx, spec.Input)
	u.SetupUs = time.Since(start).Microseconds()
	if err != nil {
		return nil, err
	}
	defer func() {
		start := time.Now()
		err = errors.Join(err, dir.close())
		u.CleanupUs += time.Since(start).Microseconds()
	}()
	// Only standalone, uncached exec gets a per-invocation environment.
	// A bypassed cacheable command must still produce the same outputs.
	if spec.Cache == nil {
		if key := engine.IdempotencyKey(ctx); key != "" {
			env := make(map[string]string, len(spec.Env)+1)
			maps.Copy(env, spec.Env)
			env[idempotencyEnv] = key
			spec.Env = env
		}
	}
	if err := r.runProcess(ctx, spec, dir, u); err != nil {
		return nil, err
	}
	if len(spec.Outputs) == 0 {
		return nil, nil
	}
	start = time.Now()
	ref, err := r.Store.Snapshot(ctx, dir.work, spec.Outputs)
	u.ArtifactUs = time.Since(start).Microseconds()
	if err != nil {
		return nil, err
	}
	return &ref, nil
}

type workdir struct{ tmp, work string }

func (d workdir) close() error {
	if err := os.RemoveAll(d.tmp); !errors.Is(err, fs.ErrPermission) {
		return err
	}
	// Build tools can leave read-only or inaccessible directories. Only
	// repair directories in this private tree, never files or symlink targets.
	if err := filepath.WalkDir(d.tmp, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			return os.Chmod(path, 0700)
		}
		return err
	}); err != nil {
		return err
	}
	return os.RemoveAll(d.tmp)
}

func (r Runner) materialize(ctx context.Context, input *artifact.Ref) (workdir, error) {
	tmp, err := os.MkdirTemp(r.TempDir, "work-")
	if err != nil {
		return workdir{}, err
	}
	dir := workdir{tmp, filepath.Join(tmp, "workspace")}
	if input == nil {
		err = os.Mkdir(dir.work, 0700)
	} else if input.Kind != "tree" {
		err = fmt.Errorf("unsupported input artifact %q", input.Kind)
	} else {
		err = r.Store.Materialize(ctx, input.Digest, dir.work)
	}
	if err != nil {
		return workdir{}, errors.Join(err, dir.close())
	}
	return dir, nil
}

func (r Runner) runProcess(ctx context.Context, spec Command, dir workdir, u *resource.Usage) error {
	err := r.launch(ctx, spec, dir, u)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s: %w", spec.Argv[0], err)
	}
	return nil
}

func (r Runner) launch(ctx context.Context, spec Command, dir workdir, u *resource.Usage) error {
	setup := time.Now()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir.tmp, "TMPDIR=" + dir.tmp}
	if parent := TraceParent(ctx); parent != "" {
		env = append(env, "TRACEPARENT="+parent)
	}
	for _, key := range slices.Sorted(maps.Keys(spec.Env)) {
		env = append(env, key+"="+spec.Env[key])
	}
	for delay := time.Millisecond; ; delay *= 2 {
		cmd := exec.CommandContext(ctx, spec.Argv[0], spec.Argv[1:]...)
		cmd.Dir, cmd.Env = dir.work, env
		cmd.Stdout = engine.LogWriter(ctx, "stdout", r.Logs)
		cmd.Stderr = engine.LogWriter(ctx, "stderr", r.Logs)
		if output, ok := ctx.Value(streamsKey{}).(streams); ok {
			cmd.Stdout, cmd.Stderr = output.stdout, output.stderr
		}
		cmd.WaitDelay = 2 * time.Second
		configureProcess(cmd)
		group, release, err := constrain(ctx, cmd)
		if err != nil {
			return engine.InvalidInput(err)
		}
		start := time.Now()
		err = cmd.Start()
		if err == nil {
			u.SetupUs += start.Sub(setup).Microseconds()
			stop := watch(ctx, cmd.Process.Pid, group, start)
			err = cmd.Wait()
			u.ProcessUs = time.Since(start).Microseconds()
			if stop != nil {
				stop()
			}
			u.Finish(cmd.ProcessState, group)
			if release != nil {
				start := time.Now()
				cleanup := release()
				u.CleanupUs += time.Since(start).Microseconds()
				if cleanup != nil {
					return engine.InvalidInput(errors.Join(err, cleanup))
				}
			}
			return err
		}
		if release != nil {
			if cleanup := release(); cleanup != nil {
				return errors.Join(err, cleanup)
			}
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
