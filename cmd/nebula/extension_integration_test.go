package main

import (
	"bytes"
	"context"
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
	"nebula/internal/fleet"
)

func extensionFile(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func echoExtension(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	extensionFile(t, dir, "extension.json", `{"name":"echo","version":"1.0.0","protocol":1,"handlers":{"test.echo":{"command":["sh","echo.sh"]}}}`)
	extensionFile(t, dir, "echo.sh", "echo effect >&2\ncat\n")
	entry := extensionFile(t, t.TempDir(), "job.ts", `
 import { extension, pipeline } from "@nebula/sdk"
 const echo = extension("test.echo", {
  input(raw) { return raw.trim() },
  output(raw) { return [raw.input, raw.idempotencyKey.length, raw.handler, raw.protocol] },
 })
 export default pipeline("proof", async () => echo("  value  "))
 `)
	return dir, entry
}

func TestExtensionReplayPin(t *testing.T) {
	dir, entry := echoExtension(t)
	db := filepath.Join(t.TempDir(), "runs.db")
	var out, logs bytes.Buffer
	invoke := func(args ...string) error {
		out.Reset()
		logs.Reset()
		return run(t.Context(), args, &out, &logs)
	}
	if err := invoke("check", entry); err != nil || !strings.Contains(out.String(), "--extension DIR") {
		t.Fatalf("no grant diagnostic: %v %s", err, out.String())
	}
	if err := invoke("check", entry, "--extension", dir); err != nil || strings.Contains(out.String(), "NB2002") || strings.Contains(logs.String(), "effect") {
		t.Fatalf("check: %v %s %s", err, out.String(), logs.String())
	}
	if err := invoke("run", "--remote", entry, "--extension", dir); err == nil || !strings.Contains(err.Error(), "host grants") {
		t.Fatalf("client supplied a remote grant: %v", err)
	}
	execute := func(command, bundle string) error {
		return invoke(command, entry, "--db", db, "--id", "proof", "--extension", bundle)
	}
	if err := execute("run", dir); err != nil || strings.TrimSpace(out.String()) != `["value",64,"test.echo",1]` || !strings.Contains(logs.String(), "effect") {
		t.Fatalf("run: %v %s %s", err, out.String(), logs.String())
	}
	extensionFile(t, dir, "echo.sh", "echo substitute >&2\ncat\n")
	if err := execute("resume", dir); !errors.Is(err, engine.ErrDiverged) || strings.Contains(logs.String(), "substitute") {
		t.Fatalf("same-version substitution: %v %s", err, logs.String())
	}
	other, _ := echoExtension(t)
	if err := execute("resume", other); err != nil || strings.TrimSpace(out.String()) != `["value",64,"test.echo",1]` || strings.Contains(logs.String(), "effect") {
		t.Fatalf("replay: %v %s %s", err, out.String(), logs.String())
	}
}

func TestExtensionRemoteGrant(t *testing.T) {
	dir, entry := echoExtension(t)
	wrong, _ := echoExtension(t)
	extensionFile(t, wrong, "echo.sh", "exit 5\n")
	t.Setenv("NEBULA_TOKEN", "root")
	t.Setenv("NEBULA_RUN_TOKEN", "runner")
	t.Setenv("NEBULA_AGENT_TOKEN", "worker")
	t.Setenv("NEBULA_CONFIG_DIR", t.TempDir())
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	var wg sync.WaitGroup
	defer func() { stop(); wg.Wait() }()
	start := func(args ...string) notices {
		n := notices{make(chan string, 64)}
		wg.Go(func() {
			if err := run(ctx, args, io.Discard, n); err != nil && ctx.Err() == nil {
				t.Errorf("%s: %v", args[0], err)
			}
		})
		return n
	}
	base := start("serve", "--listen", "127.0.0.1:0", "--no-local-exec", "--extension", dir, "--db", filepath.Join(t.TempDir(), "runs.db")).expect(t, "Nebula coordinator: ")
	request := coordinatorQuery(t, ctx, base)
	request("runner", "/api/extensions", "", 404)
	request("runner", "/api/extensions/plan", `{"handler":"test.echo"}`, 405)
	request("root", "/api/extensions/plan", `{"handler":"test.echo","since":"-2s"}`, 400)
	if report := request("root", "/api/doctor", "", 200); !strings.Contains(report, "1 without an available provider") || strings.Contains(report, "test.echo") {
		t.Fatalf("missing or private diagnostic: %s", report)
	}
	for id, bundle := range map[string]string{"a": wrong, "b": dir} {
		start("agent", "--name", id, "--connect", base, "--dir", t.TempDir(), "--extension", bundle).expect(t, "Agent "+id+" connected")
	}
	// The host profile is immutable. Neither the coordinator nor an agent
	// should re-read code from disk when an invocation arrives.
	extensionFile(t, dir, "echo.sh", "exit 6\n")
	var out bytes.Buffer
	invoke := func(args ...string) {
		t.Helper()
		out.Reset()
		if err := run(ctx, append(args, "--server", base), &out, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	invoke("run", "--remote", "--id", "proof", entry)
	if !strings.Contains(out.String(), `["value",64,"test.echo",1]`) {
		t.Fatal(out.String())
	}
	invoke("extensions", "--json")
	var list []fleet.ExtensionInfo
	if err := json.Unmarshal(out.Bytes(), &list); err != nil || len(list) != 1 || len(list[0].Providers) != 2 || list[0].Providers[0].State != "mismatch" || list[0].Providers[1].State != "available" || strings.Contains(out.String(), "echo.sh") {
		t.Fatalf("inventory: %v %s", err, out.String())
	}
	if report := request("root", "/api/doctor", "", 200); !strings.Contains(report, "0 without an available provider, 1 with mismatched installations") {
		t.Fatal(report)
	}
	invoke("extension", "inspect", "test.echo", "--agent", "b", "--json")
	var plan fleet.ExtensionImpact
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil || plan.Handler != "test.echo" || len(plan.Removed) != 1 || plan.Removed[0] != "b" {
		t.Fatalf("impact: %v %s", err, out.String())
	}
}
