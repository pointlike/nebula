//go:build unix

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"nebula/internal/extension"
)

func testClient(t testing.TB, script string) Client {
	t.Helper()
	dir := t.TempDir()
	const manifest = `{"name":"test","version":"1","protocol":1,
		"providers":{"vault":{"kind":"secrets","protocol":1,"command":["./private-tool","$(echo expanded)"]}}}`
	if err := os.WriteFile(filepath.Join(dir, "extension.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "private-tool"), []byte("#!/bin/sh\nset -eu\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	b, err := extension.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	return Client{Bundle: b, Name: "vault"}
}

func assertClean(t *testing.T, root string) {
	t.Helper()
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("provider workspace left behind: %v, %v", entries, err)
	}
}

func TestIsolatedProviderRequest(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("TMPDIR", ".")
	t.Setenv("HOME", root)
	t.Setenv("PROVIDER_CREDENTIAL", "bootstrap")
	t.Setenv("UNGRANTED", "host-only")
	t.Setenv("TRACEPARENT", "host-only")
	c := testClient(t, `
test "$#" = 1
test "$1" = '$(echo expanded)'
test "$PROVIDER_CREDENTIAL" = bootstrap
test -z "${UNGRANTED+x}${TRACEPARENT+x}"
test -n "$PATH"
test -f extension.json
test -d "$HOME"
test -d "$TMPDIR"
test ! -e "$HOME/marker"
test ! -e "$TMPDIR/marker"
touch "$HOME/marker" "$TMPDIR/marker"
rm extension.json
IFS= read -r request
test "$request" = '{"protocol":1,"operation":"resolve","config":{"id":9007199254740993},"secret":{"ref":"db/password","field":"key"}}'
echo "$request $PROVIDER_CREDENTIAL" >&2
echo '{"value":"AP8=","version":"v2"}'`)
	c.Config = json.RawMessage(`{"id": 9007199254740993}`)
	c.Env = []string{"PROVIDER_CREDENTIAL"}
	for range 2 {
		got, err := c.Call(t.Context(), "resolve", Selector{Ref: "db/password", Field: "key"}, "")
		if err != nil || string(got.Value) != "\x00\xff" || got.Version != "v2" || got.Lease != "" || !got.ExpiresAt.IsZero() {
			t.Fatalf("resolve: %+v, %v", got, err)
		}
		assertClean(t, root)
	}
}

func TestLeaseProtocol(t *testing.T) {
	c := testClient(t, `
IFS= read -r request
case "$request" in
  '{"protocol":1,"operation":"check","config":{},"secret":{"ref":"key"}}')
    echo '{"ok":true}' ;;
  '{"protocol":1,"operation":"acquire","config":{},"secret":{"ref":"key"}}')
    echo '{"value":"eA==","lease":"id:\"opaque\"","expiresAt":"2099-01-02T03:04:05Z"}' ;;
  '{"protocol":1,"operation":"renew","config":{},"secret":{"ref":"key"},"lease":"id:\"opaque\""}')
    echo '{"expiresAt":"2099-01-02T04:04:05.001+00:00"}' ;;
  '{"protocol":1,"operation":"revoke","config":{},"secret":{"ref":"key"},"lease":"id:\"opaque\""}')
    echo '{"ok":true}' ;;
  *) exit 1 ;;
esac`)
	secret := Selector{Ref: "key"}
	if _, err := c.Call(t.Context(), "check", secret, ""); err != nil {
		t.Fatal(err)
	}
	got, err := c.Call(t.Context(), "acquire", secret, "")
	if err != nil || string(got.Value) != "x" || got.Lease != `id:"opaque"` || got.ExpiresAt.IsZero() {
		t.Fatalf("acquire: %+v, %v", got, err)
	}
	next, err := c.Call(t.Context(), "renew", secret, got.Lease)
	if err != nil || !next.ExpiresAt.After(got.ExpiresAt) || next.Value != nil || next.Lease != "" {
		t.Fatalf("renew: %+v, %v", next, err)
	}
	if _, err := c.Call(t.Context(), "revoke", secret, got.Lease); err != nil {
		t.Fatal(err)
	}
}

func TestProviderFailuresArePrivate(t *testing.T) {
	for _, tc := range []struct{ name, script, want string }{
		{"exit", `echo '{"ok":true}'; exit 1`, errProcess.Error()},
		{"malformed", `echo "$request"`, errResponse.Error()},
		{"unknown code", `echo '{"error":{"code":"private-code"}}'`, errResponse.Error()},
		{"denied", `echo '{"error":{"code":"denied"}}'`, "secret provider: denied"},
		{"flood", `exec yes private`, errResponse.Error()},
		{"inherited pipe", `sleep 10 & echo '{"ok":true}'`, errProcess.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("TMPDIR", root)
			t.Setenv("CREDENTIAL", "private-credential")
			c := testClient(t, `IFS= read -r request
echo "$0 $PWD $request $CREDENTIAL" >&2
`+tc.script)
			c.Env = []string{"CREDENTIAL"}
			c.Config = json.RawMessage(`{"key":"private-config"}`)
			c.Timeout = 2 * time.Second
			got, err := c.Call(t.Context(), "revoke", Selector{Ref: "private-ref"}, "private-lease")
			if err == nil || err.Error() != tc.want || got.Value != nil || got.Lease != "" {
				t.Fatalf("revoke: %+v, %v", got, err)
			}
			assertClean(t, root)
		})
	}
}

func TestProviderTimeoutStopsProcessGroup(t *testing.T) {
	// Give the descendant a separate pipe. A bounded Wait on the provider's
	// stdout alone doesn't prove that its subprocesses actually stopped.
	fifo := filepath.Join(t.TempDir(), "notify")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	t.Setenv("NOTIFY", fifo)
	root := t.TempDir()
	t.Setenv("TMPDIR", root)
	c := testClient(t, `exec 3>"$NOTIFY"
sleep 10 >&3 &
echo ready >&3
wait`)
	c.Env = []string{"NOTIFY"}
	c.Timeout = 150 * time.Millisecond
	start := time.Now()
	if _, err := c.Call(t.Context(), "check", Selector{Ref: "key"}, ""); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Fatalf("timeout after %v: %v", time.Since(start), err)
	}
	if err := reader.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(reader); err != nil || string(data) != "ready\n" {
		t.Fatalf("expected EOF after descendant termination: %q, %v", data, err)
	}
	assertClean(t, root)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Call(ctx, "check", Selector{Ref: "key"}, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
}

func TestInvalidRequestsNeverStart(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	t.Setenv("MARKER", marker)
	c := testClient(t, `touch "$MARKER"; echo '{"ok":true}'`)
	for _, tc := range []struct{ operation, ref, lease, config, env string }{
		{"unknown", "key", "", "", ""},
		{"check", "", "", "", ""},
		{"check", "key", "lease", "", ""},
		{"renew", "key", "", "", ""},
		{"revoke", "key", "", "", ""},
		{"resolve", "key", "", `null`, ""},
		{"resolve", "key", "", `{"id":`, ""},
		{"resolve", "key", "", "{\"id\":\"\xff\"}", ""},
		{"resolve", "key", "", "", "HOME"},
		{"resolve", "key", "", "", "BAD=value"},
	} {
		c.Env = []string{"MARKER"}
		if tc.env != "" {
			c.Env = append(c.Env, tc.env)
		}
		c.Config = json.RawMessage(tc.config)
		if _, err := c.Call(t.Context(), tc.operation, Selector{Ref: tc.ref}, tc.lease); !errors.Is(err, errRequest) {
			t.Errorf("invalid request %+v: %v", tc, err)
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("provider started for an invalid invocation")
	}
	c.Name = "private-provider"
	if _, err := c.Call(t.Context(), "resolve", Selector{Ref: "private-ref"}, ""); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("unknown provider: %v", err)
	}
}

func BenchmarkCall(b *testing.B) {
	c := testClient(b, `IFS= read -r request; echo '{"value":"dG9rZW4="}'`)
	secret := Selector{Ref: "key"}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := c.Call(b.Context(), "resolve", secret, ""); err != nil {
			b.Fatal(err)
		}
	}
}
