//go:build unix

package local_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/local"
	"nebula/internal/resource"
)

func TestCommandArgumentsAndCleanup(t *testing.T) {
	dir := t.TempDir()
	store, err := artifact.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NEBULA_HOST_ONLY", "not passed")
	var log bytes.Buffer
	runner := local.Runner{Store: store, TempDir: dir, Logs: &log}
	result, err := runner.Exec(t.Context(), local.Command{
		Argv: []string{"sh", "-c", `printf '%s|%s|%s' "$1" "$MODE" "$NEBULA_HOST_ONLY"`, "test", "$(echo expanded)"},
		Env:  map[string]string{"MODE": "debug"},
	})
	if err != nil || result != nil || log.String() != "$(echo expanded)|debug|" {
		t.Fatalf("output = %q, result = %v, error = %v", log.String(), result, err)
	}
	for _, script := range []string{"echo partial > out; exit 7", "true", "echo private > ../other; ln -s ../other out"} {
		ref, err := runner.Exec(t.Context(), local.Command{Argv: []string{"sh", "-c", script}, Outputs: []string{"out"}})
		if err == nil || ref != nil {
			t.Fatalf("%q published unexpected output: %v, %v", script, ref, err)
		}
	}
	assertClean(t, dir)
}

func TestExecIdempotencyEnvironment(t *testing.T) {
	t.Setenv("NEBULA_IDEMPOTENCY_KEY", "ambient")
	r := testRunner(t)
	ctx := engine.WithInvocation(t.Context(), "job", 127)
	spec := local.Command{
		Argv: []string{"sh", "-c", `test "$NEBULA_IDEMPOTENCY_KEY" = "$1" && test "$MODE" = debug`, "test", engine.IdempotencyKey(ctx)},
		Env:  map[string]string{"MODE": "debug"},
	}
	if _, err := r.Exec(ctx, spec); err != nil || len(spec.Env) != 1 {
		t.Fatalf("named exec: %v; caller environment changed: %t", err, len(spec.Env) != 1)
	}
	for _, name := range []string{"NEBULA_IDEMPOTENCY_KEY", "NEBULA_PROGRESS_FD"} {
		spec.Env[name] = "override"
		if _, err := r.Exec(ctx, spec); err == nil {
			t.Fatalf("accepted explicit %s", name)
		}
		delete(spec.Env, name)
	}
	const absent = `test -z "${NEBULA_IDEMPOTENCY_KEY+x}"`
	if _, err := r.Exec(t.Context(), local.Command{Argv: []string{"sh", "-c", absent}}); err != nil {
		t.Fatal("anonymous exec inherited a key:", err)
	}
	raw := json.RawMessage(`{"argv":["sh","-c","test -z \"${NEBULA_IDEMPOTENCY_KEY+x}\" && echo ok > out"],"outputs":["out"],"cache":{}}`)
	for i, status := range []string{"miss", "hit", "bypass"} {
		ctx := engine.WithInvocation(t.Context(), "build", engine.ID(i+1))
		result, err := r.Handler("demo", status == "bypass")(ctx, raw)
		if err != nil || result.Cache == nil || result.Cache.Status != status {
			t.Fatalf("cache %s: %+v %v", status, result.Cache, err)
		}
	}
}

func TestExecProgressIsOptInAndSeparateFromLogs(t *testing.T) {
	r := testRunner(t)
	var logs bytes.Buffer
	r.Logs = &logs
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var got []engine.Progress
	ctx = engine.WithProgressReporter(ctx, func(p engine.Progress) {
		got = append(got, p)
		if p.Unit == "files" {
			cancel()
		}
	})
	if _, err := r.Exec(ctx, local.Command{Argv: []string{"sh", "-ec", `
		test -z "$NEBULA_PROGRESS_FD"
		printf '1 2 files\n'
	`}}); err != nil || len(got) != 0 {
		t.Fatalf("ordinary command: %v, progress=%+v", err, got)
	}
	_, err := r.Exec(ctx, local.Command{Progress: true, Argv: []string{"sh", "-ec", `
		printf '2 2 files\n'
		{
			printf '%04096d1 3 suffix\n' 0
			printf '1 2 private text\n0 -2\n1 2.3\n5 4\n1 9007199254740992\na 9\n3 4 files\n'
		} >&"$NEBULA_PROGRESS_FD"
		exec sleep 30
	`}})
	if !errors.Is(err, context.Canceled) || len(got) != 1 || got[0].Completed != 3 || got[0].Total != 4 ||
		got[0].At <= 0 || logs.String() != "1 2 files\n2 2 files\n" {
		t.Fatalf("progress=%+v logs=%q error=%v", got, logs.String(), err)
	}
}

func TestCancellationStopsChildBeforeCleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	store, err := artifact.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	runner := local.Runner{Store: store, TempDir: dir, Logs: cancelOnOutput{cancel}}
	start := time.Now()
	result, err := runner.Handler("test", false)(ctx, json.RawMessage(`{"argv":["sh","-c","sleep 10 & echo ready; wait"]}`))
	if !errors.Is(err, context.Canceled) || time.Since(start) >= 2*time.Second {
		t.Fatalf("process group did not stop promptly: %v", err)
	}
	if result.Usage == nil || result.Usage.CPUSource != resource.Rusage || result.Usage.ProcessUs <= 0 {
		t.Fatalf("canceled process not measured: %+v", result.Usage)
	}
	assertClean(t, dir)
}

func TestWorkspaceUsageBelongsToEachCommand(t *testing.T) {
	r := testRunner(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "in"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	input, err := r.Store.Snapshot(t.Context(), dir, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	scope := r.Workspace()
	defer scope.Close()
	var previous *resource.Usage
	for i, script := range []string{`test -z "${NEBULA_IDEMPOTENCY_KEY+x}" && cp in out`, "exit 5"} {
		raw, err := json.Marshal(local.Command{Input: &input, Argv: []string{"sh", "-c", script}})
		if err != nil {
			t.Fatal(err)
		}
		got, err := scope.Steps["workspace.exec"](engine.WithInvocation(t.Context(), "job", engine.ID(i+1)), raw)
		if (err != nil) != (i == 1) || got.Usage == nil || got.Usage == previous || got.Usage.CPUSource != resource.Rusage || got.Usage.ProcessUs <= 0 {
			t.Fatalf("command %d: %+v, %v", i, got.Usage, err)
		}
		previous = got.Usage
	}
}

type cancelOnOutput struct{ cancel context.CancelFunc }

func (w cancelOnOutput) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "ready") {
		w.cancel()
	}
	return len(p), nil
}

func assertClean(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "sha256" {
		t.Fatalf("workspace leak: %v, %v", entries, err)
	}
	entries, err = os.ReadDir(filepath.Join(dir, "sha256"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("unexpected objects: %v, %v", entries, err)
	}
}
