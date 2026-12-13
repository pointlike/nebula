package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
)

// A mixed bundle exercises two distinct subprocess boundaries. Its bootstrap
// grant and selector must not reach the consumer, reports or history.
func credentialFixture(t *testing.T) (bundle, config, entry, marker string) {
	t.Helper()
	bundle = t.TempDir()
	extensionFile(t, bundle, "extension.json", `{"name":"mixed","version":"1.0.0","protocol":1,
		"handlers":{"test.use":{"command":["sh","consume"]}},
		"providers":{"vault":{"kind":"secrets","protocol":1,"command":["sh","provide"]}}}`)
	extensionFile(t, bundle, "provide", `set -eu
cat >/dev/null
echo resolve >>"$PROBE_PATH"
echo "$PROBE_DATA" >&2
printf '{"value":"%s"}' "$PROBE_DATA"
`)
	extensionFile(t, bundle, "consume", `set -eu
test -z "${PROBE_DATA:-}${PROBE_PATH:-}"
test -s "$TOKEN"
cat "$TOKEN" >&2
wc -c <"$TOKEN"
`)
	dir := t.TempDir()
	config = extensionFile(t, dir, "operator.json", `{
		"providers":{"third":{"extension":"mixed","env":["PROBE_PATH","PROBE_DATA"]}},
		"secrets":{"publish":{"provider":"third","ref":"internal/registry-token"}}
	}`)
	entry = extensionFile(t, dir, "use.ts", `
import { extension, pipeline, secret } from "@nebula/sdk"
const use = extension("test.use", {
  input(raw) { return raw },
  output(raw) { return raw },
  secretFiles: { TOKEN: secret("publish") },
})
export default pipeline("use", async () => use("probe"))`)
	marker = filepath.Join(dir, "calls")
	t.Setenv("PROBE_PATH", marker)
	return
}

func TestBindingRotationAndReplay(t *testing.T) {
	bundle, config, entry, marker := credentialFixture(t)
	db := filepath.Join(t.TempDir(), "history.db")
	const canary = "credential-for-rotation-test"
	encoded := base64.StdEncoding.EncodeToString([]byte(canary))
	var out, logs bytes.Buffer
	invoke := func(args ...string) error {
		t.Helper()
		out.Reset()
		logs.Reset()
		err := run(t.Context(), args, &out, &logs)
		for _, s := range []string{canary, encoded, "internal/registry-token"} {
			if strings.Contains(out.String()+logs.String(), s) || err != nil && strings.Contains(err.Error(), s) {
				t.Fatal("sensitive CLI output")
			}
		}
		return err
	}
	t.Setenv("PROBE_DATA", encoded)
	if err := invoke("check", entry, "--extension", bundle); err != nil || !strings.Contains(out.String(), "--bindings") {
		t.Fatalf("missing requirement: %v %s", err, out.String())
	}
	if err := invoke("check", entry, "--extension", bundle, "--bindings", config); err != nil || strings.Contains(out.String(), "NB2002") {
		t.Fatalf("check: %v %s", err, out.String())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("static check resolved a secret")
	}
	if err := invoke("run", "--remote", entry, "--bindings", config); err == nil || !strings.Contains(err.Error(), "host grants") {
		t.Fatal(err)
	}
	execute := func(op, id string) error {
		return invoke(op, entry, "--id", id, "--db", db, "--extension", bundle, "--bindings", config)
	}
	if err := execute("run", "one"); err != nil || strings.TrimSpace(out.String()) != "28" {
		t.Fatalf("delivery: %v %s", err, out.String())
	}
	t.Setenv("PROBE_DATA", "")
	if err := execute("resume", "one"); err != nil || strings.TrimSpace(out.String()) != "28" {
		t.Fatalf("replay: %v %s", err, out.String())
	}
	t.Setenv("PROBE_DATA", base64.StdEncoding.EncodeToString([]byte("second-key")))
	if err := execute("run", "two"); err != nil || strings.TrimSpace(out.String()) != "10" {
		t.Fatalf("rotation: %v %s", err, out.String())
	}
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	extensionFile(t, filepath.Dir(config), "operator.json", strings.Replace(string(data), "registry-token", "replacement", 1))
	if err := execute("resume", "one"); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("selector substitution: %v", err)
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "resolve\nresolve\n" {
		t.Fatalf("unexpected provider calls: %q %v", b, err)
	}
	for _, p := range []string{db, db + "-wal"} {
		b, err := os.ReadFile(p)
		if os.IsNotExist(err) && p != db {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{canary, encoded, "internal/registry-token", "PROBE_DATA"} {
			if bytes.Contains(b, []byte(s)) {
				t.Fatal("private provider data in history")
			}
		}
	}
}

func TestRemoteBindingAccess(t *testing.T) {
	bundle, config, entry, marker := credentialFixture(t)
	t.Setenv("PROBE_DATA", base64.StdEncoding.EncodeToString([]byte("bound-credential")))
	t.Setenv("NEBULA_TOKEN", "root")
	t.Setenv("NEBULA_CONFIG_DIR", t.TempDir())
	t.Setenv("NEBULA_AGENT_TOKEN", "worker-secret")
	agents := extensionFile(t, t.TempDir(), "agents.json", `{"agents":{"worker":{"pool":"prod","tokenEnv":"NEBULA_AGENT_TOKEN"}}}`)
	db := filepath.Join(t.TempDir(), "history.db")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	start := func(args ...string) notices {
		n := notices{make(chan string, 64)}
		wg.Go(func() {
			if err := run(ctx, append(args, "--extension", bundle, "--bindings", config), io.Discard, n); err != nil && ctx.Err() == nil {
				t.Errorf("%s: %v", args[0], err)
			}
		})
		return n
	}
	base := start("serve", "--record-simulation", "--listen", "127.0.0.1:0", "--no-local-exec", "--config", agents, "--db", db).expect(t, "Nebula coordinator: ")
	query := coordinatorQuery(t, ctx, base)
	start("agent", "--name", "worker", "--dir", t.TempDir(), "--connect", base).expect(t, "Agent worker connected")
	var out bytes.Buffer
	if err := run(ctx, []string{"publish", "--project", "test", "--name", "use", "--server", base, entry}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	admin := func(change string) string { return query("root", "/api/access", change, 200) }
	admin(`{"op":"create","name":"service:client"}`)
	admin(`{"op":"grant","subject":"service:client","role":"runner","scope":"test/use"}`)
	admin(`{"op":"grant","subject":"service:client","role":"use","scope":"pool:prod"}`)
	var login struct{ Secret string }
	if err := json.Unmarshal([]byte(admin(`{"op":"issue","name":"service:client","label":"bot","ttl":"1h"}`)), &login); err != nil || login.Secret == "" {
		t.Fatal("could not create client")
	}
	query(login.Secret, "/api/bindings", "", 404)
	query(login.Secret, "/api/bindings/plan", `{"name":"publish"}`, 405)
	inventory := query("root", "/api/bindings", "", 200)
	if !strings.Contains(inventory, `"available":["worker"]`) || strings.Contains(inventory, "registry-token") || strings.Contains(inventory, "PROBE_") {
		t.Fatalf("binding inventory: %s", inventory)
	}
	store, err := history.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	launch := func(status string) {
		t.Helper()
		var res struct{ ID string }
		if err := json.Unmarshal([]byte(query(login.Secret, "/api/pipelines/test/use/run", `{}`, 202)), &res); err != nil {
			t.Fatal(err)
		}
		waitForRun(t, store, res.ID, status)
	}
	launch("failed")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("provider reached without use grant")
	}
	admin(`{"op":"grant","subject":"service:client","role":"use","scope":"secret:publish"}`)
	launch("passed")
	admin(`{"op":"revoke","subject":"service:client","role":"use","scope":"secret:publish"}`)
	launch("failed")
	if b, err := os.ReadFile(marker); err != nil || string(b) != "resolve\n" {
		t.Fatalf("unexpected provider calls: %q %v", b, err)
	}
	// Forecasting reads the asynchronously built statistics index.
	if _, err := store.ProjectStats(ctx, 64); err != nil {
		t.Fatal(err)
	}
	plan := query("root", "/api/bindings/plan", `{"name":"publish"}`, 200)
	if !strings.Contains(plan, `"removed":["worker"]`) || !strings.Contains(plan, `"pipelines":["test/use"]`) {
		t.Fatalf("binding forecast: %s", plan)
	}
}
