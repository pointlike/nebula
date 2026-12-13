//go:build unix

package local_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/binding"
	"nebula/internal/engine"
	"nebula/internal/extension"
	"nebula/internal/local"
	"nebula/internal/resource"
	"nebula/internal/scheduler"
	"nebula/internal/secrets"
)

const testCredential = "ab?token"

var (
	tokenFile = binding.Request{Env: "TOKEN_FILE", Name: "token"}
	dbFile    = binding.Request{Env: "DB_FILE", Name: "db", Type: "db/v1"}
)

func loadBindings(t testing.TB, config string, bundles ...*extension.Bundle) *secrets.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bindings.json")
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := secrets.Load(path, bundles)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func testBindings(t testing.TB) *secrets.Store {
	t.Helper()
	t.Setenv("NEBULA_TEST_SOURCE", testCredential)
	return loadBindings(t, `{
		"secrets":{"token":{"env":"NEBULA_TEST_SOURCE"}},
		"resources":{"db":{"type":"db/v1","config":{"host":"local"},"secrets":{"password":"token"}}}
	}`)
}

func bound(ctx context.Context, requests ...binding.Request) context.Context {
	return engine.WithPlacement(ctx, scheduler.Options{Bindings: requests})
}

func TestExecBindingIsolation(t *testing.T) {
	r := testRunner(t)
	r.Bindings = testBindings(t)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "bindings"), []byte("decoy"), 0600); err != nil {
		t.Fatal(err)
	}
	input, err := r.Store.Snapshot(t.Context(), src, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(r.TempDir)
	r.TempDir = "."
	var out, diag, logs bytes.Buffer
	r.Logs = &logs
	ctx := bound(engine.WithInvocation(t.Context(), "job", 1), dbFile, tokenFile)
	ctx = local.WithStreams(ctx, &out, &diag)
	marker := filepath.Join(t.TempDir(), "paths")
	var private string
	// Inspect the exact files the process used, after Wait but before cleanup.
	ctx = local.WithSampler(ctx, func(context.Context, func() resource.Usage) func() {
		return func() {
			data, err := os.ReadFile(marker)
			paths := strings.Split(string(data), "\n")
			if err != nil || len(paths) != 3 {
				t.Fatalf("missing paths: %v", err)
			}
			work, token, db := paths[0], paths[1], paths[2]
			private = filepath.Dir(token)
			if !filepath.IsAbs(token) || filepath.Dir(db) != private || strings.HasPrefix(private, work) {
				t.Fatalf("unexpected binding locations: %q", paths)
			}
			for path, mode := range map[string]os.FileMode{private: 0700, token: 0600, db: 0600} {
				if info, err := os.Lstat(path); err != nil || info.Mode().Perm() != mode {
					t.Errorf("permissions: %v, %v", info, err)
				}
			}
			if raw, err := os.ReadFile(token); err != nil || string(raw) != testCredential {
				t.Error("wrong credential")
			}
			var descriptor struct{ Secrets map[string]string }
			if raw, err := os.ReadFile(db); err != nil || json.Unmarshal(raw, &descriptor) != nil || descriptor.Secrets["password"] != token {
				t.Error("resource did not reference the same private file")
			}
		}
	})
	spec := local.Command{
		Input: &input, Outputs: []string{"."}, Env: map[string]string{"MODE": "test"},
		Argv: []string{"sh", "-ec", `
			test -z "${NEBULA_TEST_SOURCE+x}"
			test -n "$NEBULA_IDEMPOTENCY_KEY"
			test "$MODE" = test
			test "$(cat bindings)" = decoy
			printf '%s\n%s\n%s' "$PWD" "$TOKEN_FILE" "$DB_FILE" > "$1"
			cat "$TOKEN_FILE"
			cat "$TOKEN_FILE" "$DB_FILE" >&2
		`, "test", marker},
	}
	ref, err := r.Exec(ctx, spec)
	if err != nil || ref == nil || *ref != input || len(spec.Env) != 1 {
		t.Fatalf("whole-tree snapshot or caller environment changed: %+v, %v", ref, err)
	}
	if _, err := os.Stat(private); private == "" || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("binding directory remains: %v", err)
	}
	if out.Len()+diag.Len()+logs.Len() != 0 {
		t.Fatal("bound output reached a log sink")
	}
}

func TestBindingsBypassWarmCacheAndFingerprinting(t *testing.T) {
	r := testRunner(t)
	r.Bindings = testBindings(t)
	h := r.Handler("demo", false)
	input := json.RawMessage(`{"argv":["sh","-c","if test -s \"$TOKEN_FILE\"; then echo private; else echo public; fi > out"],"outputs":["out"],"cache":{}}`)
	warm, err := h(t.Context(), input)
	if err != nil || warm.Cache.Status != "miss" {
		t.Fatalf("warm cache: %+v %v", warm.Cache, err)
	}
	noTool := bytes.Replace(input, []byte(`"cache":{}`), []byte(`"cache":{"tools":["missing-nebula-tool"]}`), 1)
	for _, raw := range []json.RawMessage{input, noTool} {
		got, err := h(bound(t.Context(), tokenFile), raw)
		if err != nil || got.Cache == nil || *got.Cache != (engine.CacheInfo{Status: "bypass", Reason: "disabled"}) ||
			bytes.Equal(got.Output, warm.Output) || got.Usage == nil || got.Usage.ProcessUs == 0 {
			t.Fatalf("bound exec: %+v %v", got.Cache, err)
		}
	}
	got, err := h(t.Context(), input)
	if err != nil || got.Cache.Status != "hit" || !bytes.Equal(got.Output, warm.Output) {
		t.Fatalf("overwrote the public cache: %+v %v", got.Cache, err)
	}
}

func TestBindingValidationBeforeLaunch(t *testing.T) {
	r := testRunner(t)
	ctx := bound(t.Context(), tokenFile)
	cmd := json.RawMessage(`{"argv":["true"]}`)
	if _, err := r.Handler("", false)(ctx, cmd); !engine.IsInvalidInput(err) {
		t.Fatalf("missing grant: %v", err)
	}
	r.Bindings = testBindings(t)
	h := r.Handler("", false)
	if _, err := h(ctx, json.RawMessage(`{"argv":["true"],"env":{"TOKEN_FILE":""}}`)); !engine.IsInvalidInput(err) {
		t.Fatalf("accepted env collision: %v", err)
	}
	for _, key := range []string{"path", "HOME", "TMPDIR", "TRACEPARENT", "NEBULA_IDEMPOTENCY_KEY", "../outside", "X\nY"} {
		if _, err := h(bound(t.Context(), binding.Request{Env: key, Name: "token"}), cmd); !engine.IsInvalidInput(err) {
			t.Errorf("accepted key %q: %v", key, err)
		}
	}
	scope := r.Workspace()
	defer scope.Close()
	for name, step := range scope.Steps {
		if _, err := step(ctx, json.RawMessage(`{"argv":["true"],"paths":["."]}`)); !engine.IsInvalidInput(err) {
			t.Errorf("%s accepted bindings: %v", name, err)
		}
	}
	t.Setenv("NEBULA_TEST_SOURCE", "")
	if got, err := h(ctx, cmd); err == nil || strings.Contains(err.Error(), "NEBULA_TEST_SOURCE") || got.Usage != nil && got.Usage.ProcessUs > 0 {
		t.Fatalf("missing credential: %+v %v", got.Usage, err)
	}
	assertClean(t, r.TempDir)
}

func TestBindingExecFailuresAndLateCancellation(t *testing.T) {
	r := testRunner(t)
	var logs bytes.Buffer
	r.Bindings, r.Logs = testBindings(t), &logs
	ctx := bound(t.Context(), tokenFile)
	var exit *exec.ExitError
	if _, err := r.Exec(ctx, local.Command{Argv: []string{"sh", "-c", `cat "$TOKEN_FILE" >&2; exit 17`}}); !errors.As(err, &exit) || exit.ExitCode() != 17 || logs.Len() != 0 {
		t.Fatalf("process failure: %v", err)
	}
	// A snapshot failure can contain a filename derived from the secret.
	raw := json.RawMessage(`{"argv":["sh","-c","ln -s . \"$(cat \"$TOKEN_FILE\")\""],"outputs":["."],"cache":{}}`)
	got, err := r.Handler("", false)(ctx, raw)
	if !engine.IsInvalidResult(err) || strings.Contains(err.Error(), testCredential) || got.Output != nil ||
		got.Cache == nil || *got.Cache != (engine.CacheInfo{Status: "bypass", Reason: "disabled"}) {
		t.Fatalf("unsafe publication failure: %+v %v", got.Cache, err)
	}
	late, cancel := context.WithCancel(ctx)
	defer cancel()
	late = local.WithSampler(late, func(context.Context, func() resource.Usage) func() { return cancel })
	if _, err := r.Exec(late, local.Command{Argv: []string{"sh", "-c", "echo ok > out"}, Outputs: []string{"out"}}); !engine.IsInvalidResult(err) || errors.Is(err, context.Canceled) {
		t.Fatalf("completed command became restartable: %v", err)
	}
	assertClean(t, r.TempDir)
}

func TestExtensionRejectsCredentialResults(t *testing.T) {
	r := testRunner(t)
	r.Bindings = testBindings(t)
	// Only the resource is requested; the nested token must also be protected.
	const script = `
		test -z "${NEBULA_TEST_SOURCE+x}${TOKEN_FILE+x}"
		file=$(sed -n 's/.*"password":"\([^"]*\)".*/\1/p' "$DB_FILE")
		test -s "$file"
		cat "$file" >&2
	`
	for _, tc := range []struct{ name, reply string }{
		{"raw", `printf '{"value":"prefix%s"}' "$(cat "$file")"`},
		{"escaped-duplicate", `printf '%s' '{"k":"ab\u003ftoken","k":"public"}'`},
		{"escaped-key", `printf '%s' '{"ab\u003ftoken":null}'`},
		{"base64", `printf '%s' '"YWI/dG9rZW4="'`},
		{"escaped-base64", `printf '%s' '"YWI\/dG9rZW4="'`},
		{"wrapped-base64", `printf '%s' '"YWI/\r\ndG9rZW4="'`},
		{"url-base64", `printf '%s' '"YWI_dG9rZW4"'`},
		{"file-newline", `printf '"%s"' "$(cat "$file")"`},
		{"safe", `printf '%s' '{"ok":"\u0061","n":9007199254740993}'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "file-newline" {
				t.Setenv("NEBULA_TEST_SOURCE", testCredential+"\n")
			}
			var logs bytes.Buffer
			r.Logs = &logs
			h := r.Extension(extensionTool(t, script+tc.reply), "acme.deploy")
			got, err := h(bound(t.Context(), dbFile), json.RawMessage("null"))
			if tc.name == "safe" {
				if err != nil || string(got.Output) != `{"ok":"\u0061","n":9007199254740993}` {
					t.Fatalf("changed safe output: %v", err)
				}
			} else if !engine.IsInvalidResult(err) || got.Output != nil || strings.Contains(err.Error(), testCredential) {
				t.Fatalf("credential did not fail closed: %v", err)
			}
			if logs.Len() != 0 {
				t.Fatal("credential reached extension logs")
			}
			assertClean(t, r.TempDir)
		})
	}
}

func BenchmarkBoundExtension(b *testing.B) {
	r := local.Runner{TempDir: b.TempDir(), Bindings: testBindings(b)}
	h := r.Extension(extensionTool(b, `read -r request; echo null`), "acme.deploy")
	ctx := bound(engine.WithInvocation(b.Context(), "job", 1), tokenFile)
	input := json.RawMessage(`{"item":1}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := h(ctx, input); err != nil {
			b.Fatal(err)
		}
	}
}

func TestBindingLeaseLifetime(t *testing.T) {
	dir := t.TempDir()
	const manifest = `{"name":"issuer","version":"1","protocol":1,
		"providers":{"vault":{"kind":"secrets","protocol":1,"command":["./issue"]}}}`
	const script = `#!/bin/sh
set -eu
read -r request
case "$request" in
  *'"ref":"short-lived"'*)
    printf '{"value":"YWI/dG9rZW4=","expiresAt":"%s"}' "$EXPIRY" ;;
  *'"ref":"internal-selector"'*)
    echo "private provider detail" >&2
    echo '{"error":{"code":"denied"}}' ;;
  *'"operation":"acquire"'*)
    printf '{"value":"YWI/dG9rZW4=","lease":"opaque","expiresAt":"%s"}' "$EXPIRY" ;;
  *'"operation":"renew"'*)
    echo renew >> "$MARKER"
    exit 1 ;;
  *'"operation":"revoke"'*)
    echo revoke >> "$MARKER"
    test "$REVOKE" = ok
    echo '{"ok":true}' ;;
  *) exit 2 ;;
esac
`
	for name, content := range map[string]string{"extension.json": manifest, "issue": script} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	bundle, err := extension.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := testRunner(t)
	r.Bindings = loadBindings(t, `{
		"providers":{"vault":{"extension":"issuer","env":["MARKER","EXPIRY","REVOKE"]}},
		"secrets":{"token":{"provider":"vault","ref":"private","mode":"acquire"},
			"short":{"provider":"vault","ref":"short-lived"},
			"nested-token":{"provider":"vault","ref":"internal-selector"}},
		"resources":{"db":{"type":"db/v1","secrets":{"password":"nested-token"}}}
	}`, bundle)
	t.Run("denied", func(t *testing.T) {
		_, err := r.Exec(bound(t.Context(), dbFile), local.Command{Argv: []string{"true"}})
		if err == nil || err.Error() != "secret provider: denied" {
			t.Fatalf("expected only the public provider failure class, got %v", err)
		}
		assertClean(t, r.TempDir)
	})
	t.Run("extension-expiry", func(t *testing.T) {
		h := r.Extension(extensionTool(t, `test -s "$TOKEN_FILE"; sleep 10 & wait`), "acme.deploy")
		parent, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		ctx := bound(parent, binding.Request{Env: "TOKEN_FILE", Name: "short"})
		t.Setenv("EXPIRY", time.Now().Add(500*time.Millisecond).UTC().Format(time.RFC3339Nano))
		got, err := h(ctx, json.RawMessage("null"))
		if parent.Err() != nil || !engine.IsInvalidResult(err) || !strings.Contains(err.Error(), "expired") || got.Output != nil {
			t.Fatalf("extension did not stop on expiry: %v", err)
		}
		assertClean(t, r.TempDir)
	})
	for _, mode := range []string{"cancel", "renew", "exec-revoke", "extension-revoke"} {
		t.Run(mode, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "calls")
			t.Setenv("MARKER", marker)
			t.Setenv("REVOKE", "ok")
			expiry := time.Now().Add(time.Minute)
			if mode == "renew" {
				expiry = time.Now().Add(time.Second)
			}
			t.Setenv("EXPIRY", expiry.UTC().Format(time.RFC3339Nano))
			parent, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ctx := bound(parent, tokenFile)
			want := "revoke\n"
			if strings.HasSuffix(mode, "revoke") {
				t.Setenv("REVOKE", "fail")
				if mode == "extension-revoke" {
					h := r.Extension(extensionTool(t, `echo true`), "acme.deploy")
					if got, err := h(ctx, json.RawMessage("null")); !engine.IsInvalidResult(err) || got.Output != nil {
						t.Fatalf("completed extension: %v", err)
					}
				} else if _, err := r.Exec(ctx, local.Command{Argv: []string{"true"}}); !engine.IsInvalidResult(err) {
					t.Fatalf("completed exec: %v", err)
				}
			} else {
				if mode == "cancel" {
					ctx = local.WithSampler(ctx, func(context.Context, func() resource.Usage) func() {
						cancel() // after Start
						return func() {}
					})
				} else {
					want = "renew\nrevoke\n"
				}
				_, err := r.Exec(ctx, local.Command{Argv: []string{"sh", "-c", `sleep 10 & wait`}})
				if mode == "cancel" && !errors.Is(err, context.Canceled) || mode == "renew" && (!engine.IsInvalidResult(err) || parent.Err() != nil) {
					t.Fatalf("command did not stop on %s: %v", mode, err)
				}
			}
			if calls, err := os.ReadFile(marker); err != nil || string(calls) != want {
				t.Fatalf("provider calls %q: %v", calls, err)
			}
			assertClean(t, r.TempDir)
		})
	}
}
