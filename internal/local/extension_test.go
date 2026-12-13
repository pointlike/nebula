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

	"nebula/internal/engine"
	"nebula/internal/extension"
	"nebula/internal/local"
	"nebula/internal/resource"
)

func extensionTool(t testing.TB, script string) *extension.Bundle {
	t.Helper()
	dir := t.TempDir()
	const manifest = `{"name":"acme","version":"1.0","protocol":1,
		"handlers":{"acme.deploy":{"command":["./tool","$(echo expanded)"]}}}`
	if err := os.WriteFile(filepath.Join(dir, "extension.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tool"), []byte("#!/bin/sh\nset -eu\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	b, err := extension.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Execution must use the pinned snapshot, not the original path.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestExtensionRequestIsolationAndStreams(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("NEBULA_HOST_ONLY", "secret")
	t.Setenv("NEBULA_IDEMPOTENCY_KEY", "ambient")
	t.Setenv("TRACEPARENT", "ambient")
	b := extensionTool(t, `
test "$1" = '$(echo expanded)'
test -z "${NEBULA_HOST_ONLY+x}${NEBULA_IDEMPOTENCY_KEY+x}"
test -n "$PATH" && test -f extension.json
test ! -e "$HOME/home-marker"
test ! -e "$TMPDIR/tmp-marker"
touch "$HOME/home-marker" "$TMPDIR/tmp-marker"
rm extension.json
printf '%s\n' "${TRACEPARENT-none}" >&2
cat`)
	var logs, stdout, stderr bytes.Buffer
	r := testRunner(t)
	t.Chdir(r.TempDir)
	r.TempDir = "."
	r.Logs = &logs
	handler := r.Extension(b, "acme.deploy")
	named := engine.WithInvocation(t.Context(), "job", 7)
	named = local.WithStreams(named, &stdout, &stderr)
	named = local.WithTraceParent(named, func(context.Context) string { return "parent" })
	input := json.RawMessage(`{"n":9007199254740993, "text":"<ok>", "value":null}`)
	for _, ctx := range []context.Context{named, named, t.Context()} {
		got, err := handler(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		var req struct {
			Protocol       int
			Handler        string
			Input          json.RawMessage
			IdempotencyKey *string
		}
		if err := json.Unmarshal(got.Output, &req); err != nil || req.Protocol != 1 || req.Handler != "acme.deploy" ||
			!bytes.Equal(req.Input, input) || req.IdempotencyKey == nil || *req.IdempotencyKey != engine.IdempotencyKey(ctx) {
			t.Fatalf("unexpected request %s: %v", got.Output, err)
		}
		if got.Cache != nil || got.Usage == nil || got.Usage.CPUSource != resource.Rusage || got.Usage.ProcessUs <= 0 {
			t.Fatalf("attempt metadata: %+v", got)
		}
		assertClean(t, r.TempDir)
	}
	if stdout.Len() != 0 || stderr.String() != "parent\nparent\n" || logs.String() != "none\n" {
		t.Fatalf("stdout=%q stderr=%q logs=%q", stdout.String(), stderr.String(), logs.String())
	}
}

func TestExtensionRejectsBadInputBeforeExecution(t *testing.T) {
	var logs bytes.Buffer
	r := local.Runner{Logs: &logs}
	b := extensionTool(t, `echo started >&2; echo null`)
	handler := r.Extension(b, "acme.deploy")
	for _, input := range []string{"", `1 2`, `{"secret"`, "\"\xff\""} {
		if _, err := handler(t.Context(), json.RawMessage(input)); !engine.IsInvalidInput(err) || strings.Contains(err.Error(), "secret") {
			t.Fatalf("input %q: %v", input, err)
		}
	}
	r.ContainerOnly = true
	if _, err := r.Extension(b, "acme.deploy")(t.Context(), json.RawMessage("null")); !engine.IsInvalidInput(err) {
		t.Fatalf("host execution without grant: %v", err)
	}
	if logs.Len() != 0 {
		t.Fatal("started a process for an invalid invocation")
	}
}

func TestExtensionRetriesOnlyProcessFailures(t *testing.T) {
	for _, tc := range []struct {
		name, script, kind string
		attempts           int
	}{
		{"exit", `echo secret; exit 17`, "process", 2},
		{"empty", `:`, "invalid-result", 1},
		{"diagnostic", `echo secret`, "invalid-result", 1},
		{"multiple", `echo 'true null'`, "invalid-result", 1},
		{"utf8", `printf '"\377"'`, "invalid-result", 1},
		{"oversize", `printf '%1048576s ' null`, "invalid-result", 1},
		{"flood", `exec yes secret`, "invalid-result", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testRunner(t)
			handler := r.Extension(extensionTool(t, tc.script), "acme.deploy")
			run := engine.Run{Steps: engine.Registry{"acme.deploy": handler}}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var result engine.Result
			_, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
				if results == nil {
					var turn engine.Turn
					turn.Invocations = []engine.Invocation{{ID: 1, Name: "acme.deploy", Kind: "step"}}
					turn.Commands = []engine.Command{{ID: 1, Input: json.RawMessage("null"), Retry: &engine.Retry{Attempts: 2}}}
					return turn, nil
				}
				result = results[0]
				return engine.Turn{Output: json.RawMessage("null")}, nil
			})
			if err != nil || result.Attempt != tc.attempts || result.Failure == nil || result.Failure.Kind != tc.kind ||
				result.Output != nil || result.Usage == nil || result.Usage.ProcessUs <= 0 || strings.Contains(result.Error, "secret") {
				t.Fatalf("result %+v, failure %+v, err %v", result, result.Failure, err)
			}
			if code := result.Failure.ExitCode; tc.kind == "process" && (code == nil || *code != 17) {
				t.Fatalf("lost exit status: %+v", result.Failure)
			}
			assertClean(t, r.TempDir)
		})
	}
}

func TestExtensionStreamLimits(t *testing.T) {
	var logs bytes.Buffer
	r := local.Runner{Logs: &logs}
	b := extensionTool(t, `printf '%1048577s' x >&2; printf '%1048576s' null`)
	got, err := r.Extension(b, "acme.deploy")(t.Context(), json.RawMessage("null"))
	if err != nil || string(got.Output) != "null" || logs.Len() != 1<<20 {
		t.Fatalf("output size %d, stderr size %d, err %v", len(got.Output), logs.Len(), err)
	}
}

func TestExtensionTimeoutStopsProcessGroup(t *testing.T) {
	r := testRunner(t)
	handler := r.Extension(extensionTool(t, `sleep 10 & wait`), "acme.deploy")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	got, err := handler(ctx, json.RawMessage("null"))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) >= 2*time.Second || got.Usage == nil || got.Usage.ProcessUs <= 0 {
		t.Fatalf("timeout: usage %+v, err %v", got.Usage, err)
	}
	assertClean(t, r.TempDir)
}

func TestExtensionCleanupFailureAfterSuccess(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// The probe is removed after Wait, before workspace deletion. Force
	// cleanup to fail then race a late cancellation with publication.
	ctx = local.WithSampler(ctx, func(context.Context, func() resource.Usage) func() {
		return func() {
			if err := os.Rename(dir, filepath.Join(root, "moved")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir, nil, 0600); err != nil {
				t.Fatal(err)
			}
			cancel()
		}
	})
	r := local.Runner{TempDir: dir}
	got, err := r.Extension(extensionTool(t, "echo true"), "acme.deploy")(ctx, json.RawMessage("null"))
	if !engine.IsInvalidResult(err) || got.Output != nil || strings.Contains(err.Error(), dir) {
		t.Fatalf("completed extension: %s, err %v", got.Output, err)
	}
}

func BenchmarkExtension(b *testing.B) {
	r := local.Runner{TempDir: b.TempDir()}
	handler := r.Extension(extensionTool(b, `read -r request; echo null`), "acme.deploy")
	input := json.RawMessage(`{"item":1}`)
	ctx := engine.WithInvocation(b.Context(), "job", 1)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := handler(ctx, input); err != nil {
			b.Fatal(err)
		}
	}
}
