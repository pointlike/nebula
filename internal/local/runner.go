// Package local executes host and pinned container commands in private working directories.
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
	"nebula/internal/binding"
	"nebula/internal/engine"
	"nebula/internal/resource"
	"nebula/internal/scheduler"
	"nebula/internal/secrets"
)

type Runner struct {
	Store   *artifact.Store
	TempDir string
	Logs    io.Writer

	// Operator grants. The zero value allows only host commands.
	Runtime       string // "docker" or "podman" enables containers
	Network       bool   // permit bridge networking when requested
	ContainerOnly bool   // deny host commands, including explicit host overrides
	Bindings      *secrets.Store
}

// A workspace spans commands. Bind each command's streams at execution time,
// rather than retaining the first attempt's transport in the workspace.
type streamsKey struct{}
type streams struct{ stdout, stderr io.Writer }

func WithStreams(ctx context.Context, stdout, stderr io.Writer) context.Context {
	return context.WithValue(ctx, streamsKey{}, streams{stdout, stderr})
}

func (r Runner) streams(ctx context.Context) streams {
	if output, ok := ctx.Value(streamsKey{}).(streams); ok {
		return output
	}
	return streams{engine.LogWriter(ctx, "stdout", r.Logs), engine.LogWriter(ctx, "stderr", r.Logs)}
}

type Command struct {
	Input    *artifact.Ref     `json:"input"`
	Argv     []string          `json:"argv"`
	Env      map[string]string `json:"env,omitempty"`
	Progress bool              `json:"progress,omitempty"`
	Outputs  []string          `json:"outputs"`
	Cache    *CacheOptions     `json:"cache"`
}

const idempotencyEnv = "NEBULA_IDEMPOTENCY_KEY"
const progressEnv = "NEBULA_PROGRESS_FD"

func (spec Command) validate() error {
	if len(spec.Argv) == 0 || spec.Argv[0] == "" {
		return errors.New("exec requires a program in argv[0]")
	}
	if spec.Cache != nil && len(spec.Outputs) == 0 {
		return errors.New("caching requires declared outputs")
	}
	for key := range spec.Env {
		if key == idempotencyEnv || key == progressEnv || runtime.GOOS == "windows" && (strings.EqualFold(key, idempotencyEnv) || strings.EqualFold(key, progressEnv)) {
			return fmt.Errorf("%s is reserved by Nebula", key)
		}
		if key == "" || strings.Contains(key, "=") {
			return fmt.Errorf("invalid environment key %q", key)
		}
	}
	return artifact.Validate(spec.Outputs)
}

// Resolve grants before cache lookup, tool fingerprinting or materialization.
// A nil container is the ordinary host path; it requires no runtime discovery.
type executor struct {
	Runner
	container *container
	bindings  []binding.Request
}

func (r Runner) prepare(ctx context.Context, handler string, spec *Command) (executor, error) {
	if spec != nil {
		if err := spec.validate(); err != nil {
			return executor{}, err
		}
	}
	req := engine.Placement(ctx)
	e := executor{Runner: r, bindings: req.Bindings}
	env := req.Environment
	if env == nil && !r.ContainerOnly && len(req.Bindings) == 0 {
		return e, nil
	}
	if err := req.ValidateFor(handler); err != nil {
		return executor{}, err
	}
	if len(req.Bindings) != 0 {
		if r.Bindings == nil {
			return executor{}, errors.New("worker has no bindings configured")
		}
		if err := checkBindingEnv(req.Bindings, spec); err != nil {
			return executor{}, err
		}
	}
	grants := scheduler.Agent{
		Container: r.Runtime == "docker" || r.Runtime == "podman",
		Network:   r.Network, ContainerOnly: r.ContainerOnly,
	}
	if err := grants.CheckGrants(handler, env); err != nil {
		return executor{}, err
	}
	if env == nil {
		return e, nil
	}
	p := env.Pin
	if p.OS != runtime.GOOS || p.Arch != runtime.GOARCH {
		return executor{}, fmt.Errorf("environment %q requires %s/%s, worker is %s/%s", env.Name, p.OS, p.Arch, runtime.GOOS, runtime.GOARCH)
	}
	if p.Executor == "host" {
		return e, nil
	}
	c, err := r.prepareContainer(req)
	e.container = c
	return e, err
}

// Exec returns nil for a check with no declared outputs.
func (r Runner) Exec(ctx context.Context, spec Command) (*artifact.Ref, error) {
	e, err := r.prepare(ctx, "exec", &spec)
	if err != nil {
		return nil, err
	}
	return e.execute(ctx, spec, &resource.Usage{})
}

func (r executor) execute(ctx context.Context, spec Command, u *resource.Usage) (result *artifact.Ref, err error) {
	start := time.Now()
	dir, err := r.materialize(ctx, spec.Input)
	u.SetupUs = time.Since(start).Microseconds()
	if err != nil {
		return nil, err
	}
	defer func() {
		start := time.Now()
		if cleanup := dir.close(); cleanup != nil {
			if len(r.bindings) == 0 && err == nil {
				result, err = nil, engine.InvalidResult(cleanup)
			} else if len(r.bindings) == 0 {
				err = errors.Join(err, cleanup)
			} else if err == nil {
				result, err = nil, completedExecFailure("workspace cleanup")
			}
		}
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
		if len(r.bindings) != 0 {
			// Snapshot errors may include filenames derived from credentials.
			// The command already succeeded; never retry its effects.
			return nil, completedExecFailure("output snapshot")
		}
		if r.container != nil && ctx.Err() != nil {
			// The command already succeeded. Preemption during publication
			// must not turn its effects into a restartable cancellation.
			return nil, fmt.Errorf("%w: container completed but snapshot failed: %v", engine.ErrIndeterminate, err)
		}
		// The process already succeeded. An unusable output tree must
		// not turn a publication failure into a repeat of its effects.
		return nil, engine.InvalidResult(err)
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

func (r executor) materialize(ctx context.Context, input *artifact.Ref) (workdir, error) {
	tmp, err := os.MkdirTemp(r.TempDir, "work-")
	if err != nil {
		return workdir{}, err
	}
	dir := workdir{tmp, filepath.Join(tmp, "workspace")}
	if err := os.WriteFile(filepath.Join(tmp, ".nebula-work"), nil, 0600); err != nil {
		return workdir{}, errors.Join(err, dir.close())
	}
	if input == nil {
		err = os.Mkdir(dir.work, 0700)
	} else if input.Kind != "tree" {
		err = fmt.Errorf("unsupported input artifact %q", input.Kind)
	} else {
		err = r.Store.Materialize(ctx, input.Digest, dir.work)
	}
	if err == nil && r.container != nil {
		err = prepareBind(ctx, dir.work)
	}
	if err != nil {
		return workdir{}, errors.Join(err, dir.close())
	}
	return dir, nil
}

// A confirmed exit followed by a publication or cleanup failure is a
// definitive result. Do not let retry, recovery or preemption repeat it.
func completedExecFailure(stage string) error {
	return engine.InvalidResult(fmt.Errorf("exec completed but %s failed", stage))
}

func (r executor) runProcess(ctx context.Context, spec Command, dir workdir, u *resource.Usage) (err error) {
	// Bound commands send both streams to the null device. This also
	// excludes split writes from live observers and remote log frames.
	var output streams
	var bindingDir string
	if len(r.bindings) != 0 {
		start := time.Now()
		files, bindErr := r.bind(ctx, dir)
		u.SetupUs += time.Since(start).Microseconds()
		if bindErr != nil {
			return bindErr
		}
		defer func(parent context.Context) {
			start := time.Now()
			err = files.finish(parent, err)
			u.CleanupUs += time.Since(start).Microseconds()
		}(ctx)
		ctx, bindingDir = files.session.Context(), files.dir
		maps.Copy(files.env, spec.Env)
		spec.Env = files.env
	} else {
		output = r.streams(ctx)
	}
	if r.container != nil {
		err = r.container.launch(ctx, spec, dir.work, bindingDir, output, u)
	} else {
		p := hostProcess{argv: spec.Argv, env: spec.Env, streams: output}
		if spec.Progress && len(r.bindings) == 0 {
			defer p.progressPipe(ctx)()
		}
		var cmd *exec.Cmd
		cmd, err = p.run(ctx, dir, u)
		if err != nil && cmd != nil {
			if cmd.ProcessState == nil {
				return engine.ErrIndeterminate
			}
			if cmd.ProcessState.Success() {
				return completedExecFailure("process cleanup")
			}
		}
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if err != nil {
		return fmt.Errorf("%s: %w", spec.Argv[0], err)
	}
	return nil
}

type hostProcess struct {
	argv     []string
	env      map[string]string
	stdin    io.Reader
	progress *os.File
	streams
}

// Return the started command even on error: a successful exit can be
// followed by a pipe or governor cleanup failure.
func (p hostProcess) run(ctx context.Context, dir workdir, u *resource.Usage) (*exec.Cmd, error) {
	setup := time.Now()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir.tmp, "TMPDIR=" + dir.tmp}
	if parent := TraceParent(ctx); parent != "" {
		env = append(env, "TRACEPARENT="+parent)
	}
	for _, key := range slices.Sorted(maps.Keys(p.env)) {
		env = append(env, key+"="+p.env[key])
	}
	if p.progress != nil {
		env = append(env, progressEnv+"=3")
	}
	for delay := time.Millisecond; ; delay *= 2 {
		cmd := exec.CommandContext(ctx, p.argv[0], p.argv[1:]...)
		cmd.Dir, cmd.Env = dir.work, env
		cmd.Stdin, cmd.Stdout, cmd.Stderr = p.stdin, p.stdout, p.stderr
		if p.progress != nil {
			cmd.ExtraFiles = []*os.File{p.progress}
		}
		cmd.WaitDelay = 2 * time.Second
		configureProcess(cmd)
		group, release, err := constrain(ctx, cmd)
		if err != nil {
			return nil, engine.InvalidInput(err)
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
					return cmd, engine.InvalidInput(errors.Join(err, cleanup))
				}
			}
			return cmd, err
		}
		if release != nil {
			if cleanup := release(); cleanup != nil {
				return nil, errors.Join(err, cleanup)
			}
		}
		// A parallel fork can briefly inherit a writable descriptor for a
		// freshly extracted executable. Retry only a refused start, never Wait.
		if !errors.Is(err, syscall.ETXTBSY) || delay > 8*time.Millisecond {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}
