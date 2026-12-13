//go:build linux

package local_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/binding"
	"nebula/internal/engine"
	"nebula/internal/environment"
	"nebula/internal/local"
	"nebula/internal/scheduler"
)

func containerSpec() *environment.Spec {
	return &environment.Spec{Name: "tools", Image: "alpine:latest", Network: "none", Pin: &environment.Pin{
		Version: 1, Executor: "container", OS: "linux", Arch: runtime.GOARCH, Network: "none",
		Image: "docker.io/library/alpine@sha256:" + strings.Repeat("a", 64),
	}}
}

// This fake lives outside the bind mount. It records argv boundaries and
// consumes the actual env file, but never evaluates the command under test.
func fakeRuntime(t *testing.T, name string) (local.Runner, string) {
	t.Helper()
	dir := t.TempDir()
	const script = `#!/bin/sh
set -eu
cd "$FAKE_RUNTIME"
echo "$1" >> calls
case "$1" in
create)
  printf '%s\0' "$@" > args
  printf '%s' "${DOCKER_HOST-}|${NEBULA_IDEMPOTENCY_KEY-}|${HTTP_PROXY-}" > client
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --rm) touch auto ;;
      --name) echo "$2" > live ;;
      --mount)
        path=${2#type=bind,src=}
        path=${path%%,dst=*}
        case "$2" in
          *,dst=/workspace*) echo "$path" > work ;;
          *)
            echo "$path" > private
            stat -c '%u:%a' "$path" "$path"/* > modes
            cat "$path"/resource-*.json > resource
            cat "$path"/secret-* >&2 ;;
        esac ;;
      --env-file) cat "$2" > env ;;
      *@sha256:*) break ;;
    esac
    shift
  done
  test -d "$(cat work)"
  case "${FAIL-}" in
    create) echo "cannot create" >&2; exit 125 ;;
    cancel-create) echo ready >&2; exec sleep 15 ;;
  esac
  echo container-id
  ;;
start)
  test "$*" = "start --attach $(cat live)"
  echo guest >> "$(cat work)/out"
  echo ready
  echo diagnostic >&2
  case "${FAIL-}" in
    command) rm live; exit 17 ;;
    cleanup) exit 125 ;;
    cancel-start|cancel-cleanup) exec sleep 15 ;;
  esac
  test -f auto
  rm live auto
  if [ "${FAIL-}" = late ]; then touch complete; fi
  ;;
rm)
  if [ ! -f live ]; then echo "No such container: $4" >&2; exit 1; fi
  test "$*" = "rm --force --volumes $(cat live)"
  test -d "$(cat work)"
  rm live
  case "${FAIL-}" in
    cleanup|cancel-cleanup) echo "runtime unavailable" >&2; exit 1 ;;
  esac
  ;;
*) exit 99 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_RUNTIME", dir)
	t.Setenv("FAIL", "")
	r := testRunner(t)
	r.Runtime = name
	return r, dir
}

func readFake(t *testing.T, dir, file string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestContainerCommand(t *testing.T) {
	for _, cli := range []string{"docker", "podman"} {
		t.Run(cli, func(t *testing.T) {
			r, dir := fakeRuntime(t, cli)
			r.ContainerOnly = true
			t.Setenv("NEBULA_IDEMPOTENCY_KEY", "ambient")
			t.Setenv("DOCKER_HOST", "operator")
			t.Setenv("HTTP_PROXY", "secret-proxy")
			env := containerSpec()
			if cli == "podman" {
				r.Network = true
				env.Network, env.Pin.Network = "bridge", "bridge"
			}
			ctx := engine.WithPlacement(t.Context(), scheduler.Options{Environment: env,
				Resources: scheduler.Resources{CPUMillis: 1250, Memory: 67108864}, PreferredCPUMillis: 3000})
			ctx = engine.WithInvocation(ctx, "run", 9)
			ctx = local.WithTraceParent(ctx, func(context.Context) string { return "parent" })
			var stdout, stderr bytes.Buffer
			ctx = local.WithStreams(ctx, &stdout, &stderr)
			cmd := local.Command{
				Argv:    []string{"guest-only", "--privileged", "$(echo expanded)", "", "a b"},
				Env:     map[string]string{"TOKEN": "secret=abc $HOME", "DOCKER_HOST": "guest", "PATH": "/guest/bin"},
				Outputs: []string{"out"},
			}
			raw, _ := json.Marshal(cmd)
			got, err := r.Handler("demo", false)(ctx, raw)
			if err != nil || stdout.String() != "ready\n" || stderr.String() != "diagnostic\n" {
				t.Fatalf("run: %v; stdout %q, stderr %q", err, stdout.String(), stderr.String())
			}
			var ref artifact.Ref
			if json.Unmarshal(got.Output, &ref) != nil || r.Store.Verify(ctx, ref) != nil {
				t.Fatalf("missing output %s", got.Output)
			}
			if u := got.Usage; u == nil || min(u.SetupUs, u.ProcessUs, u.CleanupUs, u.ArtifactUs) <= 0 || u.CPUSource != "" {
				t.Fatalf("unexpected container usage: %+v", u)
			}
			key := engine.IdempotencyKey(ctx)
			file := readFake(t, dir, "env")
			client := "operator||"
			if cli == "podman" {
				client += "secret-proxy" // client may use it for pulling, --http-proxy=false prevents forwarding
			}
			if file != "DOCKER_HOST=guest\nHOME=/tmp\nNEBULA_IDEMPOTENCY_KEY="+key+"\nPATH=/guest/bin\nTMPDIR=/tmp\nTOKEN=secret=abc $HOME\nTRACEPARENT=parent\n" ||
				readFake(t, dir, "client") != client {
				t.Fatalf("unexpected environment: %q", file)
			}
			args := strings.Split(strings.TrimSuffix(readFake(t, dir, "args"), "\x00"), "\x00")
			i := slices.Index(args, env.Pin.Image)
			if i < 0 || !slices.Equal(args[i+1:], cmd.Argv) {
				t.Fatalf("wrong image or command: %q", args)
			}
			flags := strings.Join(args[:i], " ")
			uid, gid := os.Geteuid(), os.Getegid()
			if uid == 0 {
				uid, gid = 65534, 65534
			}
			if gid == 0 {
				gid = 65534
			}
			for _, want := range []string{"--rm", "--pull=missing", "--platform linux/" + runtime.GOARCH, "--network " + env.Network,
				"--workdir /workspace", "--entrypoint=", "--cap-drop=ALL", "--security-opt=no-new-privileges",
				"--read-only", "--tmpfs /tmp:", "--cpus 1.25", "--memory 67108864", fmt.Sprintf("--user %d:%d", uid, gid)} {
				if !strings.Contains(flags, want) {
					t.Errorf("missing %q in %s", want, flags)
				}
			}
			if cli == "podman" && (!strings.Contains(flags, "--http-proxy=false") || os.Geteuid() != 0 && !strings.Contains(flags, "--userns=keep-id")) {
				t.Errorf("missing Podman options: %s", flags)
			}
			if cli == "docker" && (!strings.Contains(flags, "--env HTTP_PROXY") || !strings.Contains(flags, "--env https_proxy")) {
				t.Errorf("implicit client proxies not disabled: %s", flags)
			}
			work := strings.TrimSpace(readFake(t, dir, "work"))
			if strings.Contains(flags, key) || strings.Contains(flags, "secret") || strings.Contains(flags, env.Image) ||
				strings.Count(flags, "--mount") != 1 || !strings.Contains(flags, "src="+work+",dst=/workspace") ||
				filepath.Base(work) != "workspace" || filepath.Dir(filepath.Dir(work)) != r.TempDir {
				t.Errorf("unsafe flags: %s", flags)
			}
			if _, err := os.Stat(work); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("workspace remains: %v", err)
			}
			if calls := readFake(t, dir, "calls"); calls != "create\nstart\n" {
				t.Fatalf("unexpected runtime calls: %q", calls)
			}
		})
	}
}

func TestContainerCacheAndGrants(t *testing.T) {
	r, dir := fakeRuntime(t, "docker")
	handle := r.Handler("demo", false)
	raw := json.RawMessage(`{"argv":["sh","-c","echo host > out"],"outputs":["out"],"cache":{}}`)
	host := containerSpec()
	host.Pin = &environment.Pin{Version: 1, Executor: "host", OS: runtime.GOOS, Arch: runtime.GOARCH}
	ctx := engine.WithInvocation(t.Context(), "job", 1)
	warm, err := handle(engine.WithPlacement(ctx, scheduler.Options{Environment: host}), raw)
	if err != nil || warm.Cache.Status != "miss" {
		t.Fatalf("host override: %+v %v", warm, err)
	}
	got, err := handle(engine.WithPlacement(ctx, scheduler.Options{Environment: containerSpec()}), raw)
	if err != nil || got.Cache == nil || got.Cache.Status != "bypass" || got.Cache.Reason != "container execution" ||
		got.Cache.Key != "" || bytes.Equal(got.Output, warm.Output) || strings.Contains(readFake(t, dir, "env"), "IDEMPOTENCY") {
		t.Fatalf("container: %+v %v", got, err)
	}
	if hit, err := handle(ctx, raw); err != nil || hit.Cache.Status != "hit" || !bytes.Equal(hit.Output, warm.Output) {
		t.Fatalf("invalidated host cache: %+v %v", hit, err)
	}
	r.ContainerOnly = true
	for _, env := range []*environment.Spec{nil, host} {
		if got, err := r.Handler("demo", false)(engine.WithPlacement(ctx, scheduler.Options{Environment: env}), raw); !engine.IsInvalidInput(err) || got.Cache != nil {
			t.Fatalf("host cache bypassed grants: %+v %v", got, err)
		}
	}
}

func TestContainerInvalidRequestsNeverLaunch(t *testing.T) {
	r, dir := fakeRuntime(t, "docker")
	for _, mode := range []string{"missing pin", "version", "arch", "network", "bridge", "digest", "repository", "unqualified", "grant", "runtime", "platform"} {
		t.Run(mode, func(t *testing.T) {
			r := r
			env := containerSpec()
			opt := scheduler.Options{Environment: env}
			switch mode {
			case "missing pin":
				env.Pin = nil
			case "version":
				env.Pin.Version++
			case "arch":
				env.Pin.Arch = "other"
			case "network":
				env.Pin.Network = "bridge"
			case "bridge":
				env.Network, env.Pin.Network = "bridge", "bridge"
			case "digest":
				env.Pin.Image = "docker.io/library/alpine:latest"
			case "repository":
				env.Image = "busybox"
			case "unqualified":
				env.Pin.Image = strings.TrimPrefix(env.Pin.Image, "docker.io/library/")
			case "grant":
				r.Runtime = ""
			case "runtime":
				r.Runtime = "/bin/sh"
			case "platform":
				opt.Requires.OS = "other"
			}
			got, err := r.Handler("demo", false)(engine.WithPlacement(t.Context(), opt), json.RawMessage(`{"argv":["true"]}`))
			if !engine.IsInvalidInput(err) || got.Usage != nil {
				t.Fatalf("unexpected attempt: %+v %v", got, err)
			}
		})
	}
	ctx := engine.WithPlacement(t.Context(), scheduler.Options{Environment: containerSpec()})
	for _, env := range []map[string]string{
		{"NEBULA_IDEMPOTENCY_KEY": "bad"}, {" NEBULA_IDEMPOTENCY_KEY": "bad"}, {"X\nNEBULA_IDEMPOTENCY_KEY": "bad"},
		{"*": ""}, {"X": "value\nNEBULA_IDEMPOTENCY_KEY=bad"}, {"X": "value\r"}, {"X": "value\x00"},
	} {
		if _, err := r.Exec(ctx, local.Command{Argv: []string{"true"}, Env: env}); err == nil {
			t.Errorf("accepted environment %q", env)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "calls")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid request reached the runtime")
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := r.Exec(ctx, local.Command{Argv: []string{"/bin/true"}}); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("missing runtime: %v", err)
	}
	assertClean(t, r.TempDir)
}

func TestContainerFailuresCleanUpBeforePublication(t *testing.T) {
	for _, mode := range []string{"create", "command", "cancel-create", "cancel-start", "cleanup", "cancel-cleanup"} {
		t.Run(mode, func(t *testing.T) {
			r, dir := fakeRuntime(t, "docker")
			t.Setenv("FAIL", mode)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if strings.HasPrefix(mode, "cancel-") {
				r.Logs = cancelOnOutput{cancel}
			}
			ctx = engine.WithPlacement(ctx, scheduler.Options{Environment: containerSpec()})
			got, err := r.Handler("demo", false)(ctx, json.RawMessage(`{"argv":["check"],"outputs":["out"]}`))
			if err == nil || got.Output != nil || got.Usage == nil || got.Usage.CleanupUs <= 0 {
				t.Fatalf("unexpected outcome: %+v %v", got, err)
			}
			want := "create\nstart\nrm\n"
			if strings.HasSuffix(mode, "create") {
				want = "create\nrm\n"
			}
			if calls := readFake(t, dir, "calls"); calls != want {
				t.Fatalf("runtime calls: %q", calls)
			}
			if _, e := os.Stat(filepath.Join(dir, "live")); !errors.Is(e, os.ErrNotExist) {
				t.Fatalf("container remains: %v", e)
			}
			var exit *exec.ExitError
			switch mode {
			case "command":
				if !errors.As(err, &exit) || exit.ExitCode() != 17 || strings.Contains(err.Error(), "remove container") {
					t.Fatalf("lost exit status: %v", err)
				}
			case "cancel-create", "cancel-start":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("lost cancellation: %v", err)
				}
			case "cleanup", "cancel-cleanup":
				if !errors.Is(err, engine.ErrIndeterminate) || errors.Is(err, engine.ErrOutcomeLost) || errors.Is(err, context.Canceled) {
					t.Fatalf("unconfirmed stop could be restarted: %v", err)
				}
			}
			assertClean(t, r.TempDir)
		})
	}
}

// Deliver cancellation at the first context check after the client exits.
// This selects the completion/preemption race without relying on timing.
type cancelAfterExit struct {
	context.Context
	cancel context.CancelFunc
	marker string
}

func (c cancelAfterExit) Err() error {
	if _, err := os.Stat(c.marker); err == nil {
		c.cancel()
	}
	return c.Context.Err()
}

func TestContainerLatePreemptionDoesNotRepeatEffects(t *testing.T) {
	for _, publish := range []bool{false, true} {
		r, dir := fakeRuntime(t, "docker")
		t.Setenv("FAIL", "late")
		ctx, cancel := context.WithCancel(engine.WithPlacement(t.Context(), scheduler.Options{Environment: containerSpec()}))
		late := cancelAfterExit{ctx, cancel, filepath.Join(dir, "complete")}
		cmd := local.Command{Argv: []string{"effect"}}
		if publish {
			cmd.Outputs = []string{"out"}
		}
		_, err := r.Exec(late, cmd)
		canceled := late.Err()
		cancel()
		if canceled == nil || !publish && err != nil || publish && !errors.Is(err, engine.ErrIndeterminate) ||
			errors.Is(err, context.Canceled) || errors.Is(err, engine.ErrOutcomeLost) {
			t.Fatalf("publish=%v, late cancellation returned %v", publish, err)
		}
		if calls := readFake(t, dir, "calls"); calls != "create\nstart\n" {
			t.Fatalf("unexpected runtime calls: %q", calls)
		}
	}
}

func TestContainerWorkspaceSharesOnlyTheWorkingCopy(t *testing.T) {
	r, dir := fakeRuntime(t, "podman")
	r.ContainerOnly = true
	input, err := r.Store.Snapshot(t.Context(), t.TempDir(), []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	scope := r.Workspace()
	defer scope.Close()
	cmd, _ := json.Marshal(local.Command{Input: &input, Argv: []string{"build"}})
	selection, _ := json.Marshal(map[string]any{"input": input, "paths": []string{"out"}})
	if _, err := scope.Steps["workspace.exec"](t.Context(), cmd); !engine.IsInvalidInput(err) {
		t.Fatalf("accepted host workspace: %v", err)
	}
	ctx := engine.WithPlacement(t.Context(), scheduler.Options{Environment: containerSpec()})
	var work string
	for i := range 2 {
		got, err := scope.Steps["workspace.exec"](engine.WithInvocation(ctx, "run", engine.ID(i+1)), cmd)
		if err != nil || got.Usage == nil || got.Usage.ProcessUs <= 0 || strings.Contains(readFake(t, dir, "env"), "IDEMPOTENCY") {
			t.Fatalf("command %d: %+v %v", i, got, err)
		}
		path := readFake(t, dir, "work")
		if i == 1 && path != work {
			t.Fatal("second command received a new workspace")
		}
		work = path
	}
	other := containerSpec()
	other.Pin.Image = "docker.io/library/alpine@sha256:" + strings.Repeat("b", 64)
	if _, err := scope.Steps["workspace.exec"](engine.WithPlacement(ctx, scheduler.Options{Environment: other}), cmd); err == nil {
		t.Fatal("workspace accepted a different pinned image")
	}
	result, err := scope.Steps["workspace.snapshot"](ctx, selection)
	var ref artifact.Ref
	if err != nil || json.Unmarshal(result.Output, &ref) != nil {
		t.Fatalf("snapshot: %+v %v", result, err)
	}
	dest := filepath.Join(t.TempDir(), "result")
	if err := r.Store.Materialize(ctx, ref.Digest, dest); err != nil || readFake(t, dest, "out") != "guest\nguest\n" {
		t.Fatalf("missing intermediate state: %v", err)
	}
}

func TestContainerBindingMount(t *testing.T) {
	for _, cli := range []string{"docker", "podman"} {
		t.Run(cli, func(t *testing.T) {
			r, dir := fakeRuntime(t, cli)
			var logs bytes.Buffer
			r.Bindings, r.Logs = testBindings(t), &logs
			ctx := engine.WithPlacement(t.Context(), scheduler.Options{
				Environment: containerSpec(), Bindings: []binding.Request{dbFile, tokenFile},
			})
			h := r.Handler("", false)
			spec := json.RawMessage(`{"argv":["deploy"],"outputs":["out"],"cache":{}}`)
			got, err := h(ctx, spec)
			if err != nil || got.Cache == nil || got.Cache.Reason != "disabled" || logs.Len() != 0 {
				t.Fatalf("bound container: %+v %v", got.Cache, err)
			}
			private := strings.TrimSpace(readFake(t, dir, "private"))
			work := strings.TrimSpace(readFake(t, dir, "work"))
			mount := "type=bind,src=" + private + ",dst=/run/nebula-bindings"
			if cli == "podman" {
				mount += ",relabel=private"
			}
			args := strings.Split(readFake(t, dir, "args"), "\x00")
			if strings.HasPrefix(private, work) || !slices.Contains(args, mount+",readonly") || !slices.Contains(args, "--log-driver=none") {
				t.Fatalf("invalid private mount: %q", args)
			}
			uid := os.Geteuid()
			if uid == 0 {
				uid = 65534
			}
			if got := readFake(t, dir, "modes"); got != fmt.Sprintf("%d:700\n%d:600\n%d:600\n", uid, uid, uid) {
				t.Fatalf("wrong binding access: %q", got)
			}
			env := readFake(t, dir, "env")
			resource := readFake(t, dir, "resource")
			if !strings.Contains(env, "DB_FILE=/run/nebula-bindings/resource-0.json\n") ||
				!strings.Contains(env, "TOKEN_FILE=/run/nebula-bindings/secret-0\n") ||
				!strings.Contains(resource, `"password":"/run/nebula-bindings/secret-0"`) ||
				strings.Contains(env+resource+strings.Join(args, " "), testCredential) {
				t.Fatal("invalid container-visible bindings")
			}
			if _, err := os.Stat(private); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("private files remain: %v", err)
			}
			t.Setenv("FAIL", "command")
			if _, err := h(ctx, spec); err == nil || logs.Len() != 0 {
				t.Fatalf("failed command: %v", err)
			}
			if _, err := os.Stat(strings.TrimSpace(readFake(t, dir, "private"))); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("private files remain after failure: %v", err)
			}
		})
	}
}

func TestDockerBindingReadOnly(t *testing.T) {
	digest := os.Getenv("NEBULA_TEST_DOCKER_ALPINE")
	if digest == "" {
		t.Skip("set NEBULA_TEST_DOCKER_ALPINE to the sha256 digest of a local Alpine image")
	}
	r := testRunner(t)
	r.Runtime, r.Bindings = "docker", testBindings(t)
	env := containerSpec()
	env.Pin.Image = "docker.io/library/alpine@" + digest
	ctx := engine.WithPlacement(t.Context(), scheduler.Options{Environment: env, Bindings: []binding.Request{dbFile, tokenFile}})
	_, err := r.Exec(ctx, local.Command{Argv: []string{"sh", "-ec", `
		test -z "${NEBULA_TEST_SOURCE+x}"
		test "$(id -u)" != 0
		grep -F "\"password\":\"$TOKEN_FILE\"" "$DB_FILE"
		test "$(wc -c < "$TOKEN_FILE")" -eq 8
		if echo overwrite > "$TOKEN_FILE"; then exit 1; fi
		if touch "$(dirname "$TOKEN_FILE")/extra"; then exit 1; fi
	`}})
	if err != nil {
		t.Fatal(err)
	}
	assertClean(t, r.TempDir)
}

func TestContainerBindingMountInjection(t *testing.T) {
	r, dir := fakeRuntime(t, "docker")
	r.Bindings = testBindings(t)
	r.TempDir = filepath.Join(r.TempDir, "data,dst=elsewhere")
	if err := os.Mkdir(r.TempDir, 0700); err != nil {
		t.Fatal(err)
	}
	ctx := engine.WithPlacement(t.Context(), scheduler.Options{Environment: containerSpec(), Bindings: []binding.Request{tokenFile}})
	if _, err := r.Exec(ctx, local.Command{Argv: []string{"true"}}); !engine.IsInvalidInput(err) {
		t.Fatalf("unsafe --mount source: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "calls")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid mount reached runtime")
	}
	if entries, err := os.ReadDir(r.TempDir); err != nil || len(entries) != 0 {
		t.Fatalf("binding files remain: %v %v", entries, err)
	}
}
