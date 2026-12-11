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
	for i, script := range []string{"cp in out", "exit 5"} {
		raw, err := json.Marshal(local.Command{Input: &input, Argv: []string{"sh", "-c", script}})
		if err != nil {
			t.Fatal(err)
		}
		got, err := scope.Steps["workspace.exec"](t.Context(), raw)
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
