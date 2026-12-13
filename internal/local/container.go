package local

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"nebula/internal/engine"
	"nebula/internal/environment"
	"nebula/internal/resource"
	"nebula/internal/scheduler"
)

type container struct {
	cli    string
	podman bool
	pin    environment.Pin
	limits scheduler.Resources
}

func (r Runner) prepareContainer(req scheduler.Options) (*container, error) {
	cli, err := exec.LookPath(r.Runtime)
	if err != nil {
		return nil, fmt.Errorf("container runtime: %w", err)
	}
	return &container{cli, r.Runtime == "podman", *req.Environment.Pin, req.Resources}, nil
}

func (c *container) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, c.cli, args...)
	configureProcess(cmd)
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

// --rm covers normal exits, even after the runner dies. Use a name known
// before create so cancellation and client errors can also remove containers
// that never started or whose ID the client never received.
func (c *container) launch(ctx context.Context, spec Command, work, bindings string, output streams, u *resource.Usage) (err error) {
	setup := time.Now()
	name := "nebula-" + rand.Text()
	create, err := c.create(ctx, name, work, bindings, spec)
	if err != nil {
		u.SetupUs += time.Since(setup).Microseconds()
		return engine.InvalidInput(err)
	}
	create.Stderr = output.stderr
	err = create.Run()
	u.SetupUs += time.Since(setup).Microseconds()
	started := false
	defer func() {
		if err == nil || create.Process == nil || engine.IsInvalidResult(err) {
			return
		}
		start := time.Now()
		if cleanup := c.remove(name); cleanup != nil {
			if started {
				// Killing the client does not prove that the workload stopped.
				// Don't let preemption classify this as safe to restart.
				err = fmt.Errorf("%w: %v; %v", engine.ErrIndeterminate, err, cleanup)
			} else {
				err = errors.Join(err, cleanup)
			}
		}
		u.CleanupUs += time.Since(start).Microseconds()
	}()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("create container %s: %w", c.pin.Image, err)
	}

	// start --attach returns the command's exit code. The CLI's own rusage
	// and host cgroup are not measurements of the container.
	cmd := c.command(ctx, "start", "--attach", name)
	cmd.Stdout, cmd.Stderr = output.stdout, output.stderr
	start := time.Now()
	err = cmd.Run()
	started = cmd.Process != nil
	u.ProcessUs = time.Since(start).Microseconds()
	// A successful exit wins a race with late cancellation.
	if err != nil && started && bindings != "" {
		if cmd.ProcessState == nil {
			return engine.ErrIndeterminate
		}
		if cmd.ProcessState.Success() {
			return completedExecFailure("container result collection")
		}
	}
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (c *container) remove(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	msg, err := c.command(ctx, "rm", "--force", "--volumes", name).CombinedOutput()
	if err != nil && !strings.Contains(strings.ToLower(string(msg)), "no such container") {
		return fmt.Errorf("remove container %s: %w", name, err)
	}
	return nil
}

const nobody = 65534

// Docker can inject even credential-bearing proxies from client config.json.
// Bare --env names suppress those defaults if absent from the CLI environment.
var dockerProxies = []string{
	"HTTP_PROXY", "HTTPS_PROXY", "FTP_PROXY", "NO_PROXY", "ALL_PROXY",
	"http_proxy", "https_proxy", "ftp_proxy", "no_proxy", "all_proxy",
}

// A root worker still runs the build as an unprivileged user. Only change
// the private copy, once at materialization, without following symbolic links.
func prepareBind(ctx context.Context, work string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	return filepath.WalkDir(work, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return os.Lchown(path, nobody, nobody)
	})
}

func (c *container) mount(src, dst string) (string, error) {
	src, err := filepath.Abs(src)
	if err != nil {
		return "", err
	}
	// --mount has its own CSV grammar, independent of shell quoting.
	if strings.ContainsAny(src, ",\"\r\n") {
		return "", errors.New("unsupported character in container mount path")
	}
	mount := "type=bind,src=" + src + ",dst=" + dst
	if c.podman {
		mount += ",relabel=private"
	}
	return mount, nil
}

func (c *container) create(ctx context.Context, name, work, bindings string, spec Command) (*exec.Cmd, error) {
	mount, err := c.mount(work, "/workspace")
	if err != nil {
		return nil, err
	}
	uid, gid := os.Geteuid(), os.Getegid()
	args := []string{
		"create", "--rm", "--name", name, "--pull=missing", "--platform", c.pin.OS + "/" + c.pin.Arch,
		"--network", c.pin.Network, "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges",
		"--no-healthcheck", "--tmpfs", "/tmp:rw,exec,nosuid,nodev,mode=1777", "--workdir", "/workspace",
		"--entrypoint=", "--env-file", "/dev/stdin",
	}
	if c.podman {
		args = append(args, "--http-proxy=false")
		if uid != 0 {
			args = append(args, "--userns=keep-id")
		}
	} else {
		for _, k := range dockerProxies {
			if _, explicit := spec.Env[k]; !explicit {
				args = append(args, "--env", k)
			}
		}
	}
	if uid == 0 {
		uid, gid = nobody, nobody
	}
	if gid == 0 {
		gid = nobody
	}
	args = append(args, "--user", fmt.Sprintf("%d:%d", uid, gid), "--mount", mount)
	if bindings != "" {
		private, err := c.mount(bindings, containerBindings)
		if err != nil {
			return nil, err
		}
		// Avoid persisting output in the runtime's own log store too.
		args = append(args, "--mount", private+",readonly", "--log-driver=none")
	}
	cpu := c.limits.CPUMillis
	if cpu == 0 {
		cpu = 1000
	}
	if cpu < 10 {
		// The shortest legal CFS quota is 1 ms; use a 1 s period here.
		args = append(args, "--cpu-period=1000000", "--cpu-quota", strconv.FormatInt(cpu*1000, 10))
	} else {
		args = append(args, "--cpus", strconv.FormatFloat(float64(cpu)/1000, 'f', -1, 64))
	}
	if n := c.limits.Memory; n > 0 {
		args = append(args, "--memory", strconv.FormatInt(n, 10))
	}
	env, err := containerEnv(ctx, spec.Env)
	if err != nil {
		return nil, err
	}
	if _, ok := spec.Env[idempotencyEnv]; !ok {
		// Also remove an image-supplied key. Docker interprets a bare -e
		// name absent from the client environment as an unset operation.
		if c.podman {
			args = append(args, "--unsetenv", idempotencyEnv)
		} else {
			args = append(args, "--env", idempotencyEnv)
		}
	}
	args = append(args, c.pin.Image)
	cmd := c.command(ctx, append(args, spec.Argv...)...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool {
		k, _, _ := strings.Cut(v, "=")
		return k == idempotencyEnv || !c.podman && slices.Contains(dockerProxies, k)
	})
	cmd.Stdin = strings.NewReader(env)
	return cmd, nil
}

var containerEnvKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Pipe the env file directly to create. Values never enter the CLI's argv,
// its own environment (e.g. DOCKER_HOST, PATH, LD_PRELOAD), or the workspace.
func containerEnv(ctx context.Context, explicit map[string]string) (string, error) {
	env := map[string]string{"HOME": "/tmp", "TMPDIR": "/tmp"}
	if parent := TraceParent(ctx); parent != "" {
		env["TRACEPARENT"] = parent
	}
	maps.Copy(env, explicit)
	var file strings.Builder
	for _, k := range slices.Sorted(maps.Keys(env)) {
		if !containerEnvKey.MatchString(k) {
			return "", fmt.Errorf("invalid container environment key %q", k)
		}
		if strings.ContainsAny(env[k], "\r\n\x00") {
			return "", fmt.Errorf("container environment value for %q must be a single line without NUL", k)
		}
		file.WriteString(k + "=" + env[k] + "\n")
	}
	return file.String(), nil
}
