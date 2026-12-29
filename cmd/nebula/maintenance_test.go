package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/maintenance"
)

func TestBackupAndResumeSuspendedBuild(t *testing.T) {
	dir := t.TempDir()
	src, objects := filepath.Join(dir, "src"), filepath.Join(dir, "store")
	path, backup := filepath.Join(dir, "jobs.db"), filepath.Join(dir, "backup")
	entry := filepath.Join(dir, "main.ts")
	if err := os.Mkdir(src, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "file"), []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	code := `import {pipeline,step} from "@nebula/sdk"
	import {snapshot} from "@nebula/sdk/build"
	import {signal} from "@nebula/sdk/events"
	const delivered=signal("delivered",v=>v)
	export default pipeline("release", async()=>{
		const ref=await snapshot(".")
		await step("log")("built")
		const receipt=await delivered({key:"v1",timeout:"1d"})
		return [ref.digest, receipt.data]
	})`
	if err := os.WriteFile(entry, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	cli := func(op string, more ...string) string {
		t.Helper()
		var out bytes.Buffer
		args := append([]string{op, "--db", path}, more...)
		if err := run(t.Context(), args, &out, &logs); err != nil {
			t.Fatalf("%s: %v\n%s", op, err, logs.String())
		}
		return out.String()
	}
	build := []string{"--id", "release", "--allow-read", src, "--artifacts", objects, entry}
	if got := cli("run", build...); !strings.Contains(got, "waiting") {
		t.Fatal(got)
	}
	cli("pin", "release")
	cli("backup", "--artifacts", objects, backup)
	if err := os.Rename(objects, objects+".old"); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(dir, "restored.db")
	cli("restore", "--artifacts", objects, backup)
	cli("doctor", "--artifacts", objects)
	cli("verify", "--artifacts", objects)
	cli("compact")
	var r maintenance.Report
	if err := json.Unmarshal([]byte(cli("storage", "--json", "--artifacts", objects)), &r); err != nil || r.Pins != 1 {
		t.Fatalf("report: %+v %v", r, err)
	}
	cli("signal", "--id", "received", "--key", "v1", "--data", `"ok"`, "release", "delivered")
	got := cli("resume", build...)
	if !strings.Contains(got, `"ok"`) || !strings.Contains(got, "sha256:") || cli("resume", build...) != got || logs.String() != "built\n" {
		t.Fatalf("resume: %s, effects: %s", got, logs.String())
	}
}

func TestStorageAdminAndScheduledRetention(t *testing.T) {
	t.Setenv("NEBULA_TOKEN", "operator")
	t.Setenv("NEBULA_RUN_TOKEN", "runner")
	dir := t.TempDir()
	file, db := filepath.Join(dir, "config.json"), filepath.Join(dir, "jobs.db")
	if err := os.WriteFile(file, []byte(`{"retention":{"runs":"10d","logs":"24h","keepLast":3}}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	h, err := history.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	for i, id := range []string{"old", "a", "b", "c"} {
		if err := h.Append(ctx, id, 0, engine.Event{Kind: engine.Started, At: 1, Definition: "test"}); err != nil {
			t.Fatal(err)
		}
		if err := h.Append(ctx, id, 1, engine.Event{Kind: engine.Finished, At: int64(i + 2)}); err != nil {
			t.Fatal(err)
		}
	}
	logs := notices{make(chan string, 16)}
	result := make(chan error, 1)
	go func() { result <- serve(ctx, []string{"--listen", "127.0.0.1:0", "--db", db, "--config", file}, logs) }()
	defer func() {
		stop()
		if err := <-result; err != nil {
			t.Error(err)
		}
	}()
	q := coordinatorQuery(t, ctx, logs.expect(t, "Nebula coordinator: "))
	q("runner", "/api/storage", "", 404)
	q("", "/api/storage", "", 401)
	q("runner", "/api/storage/plan", "{}", 405)
	q("", "/api/storage/plan", "{}", 401)
	deadline := time.Now().Add(5 * time.Second)
	for {
		events, err := h.Load(ctx, "old")
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("scheduled prune did not retire the oldest run: %v", err)
		}
		if len(events) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Omitting keepLast and logs must disable the configured rules for
	// this request only. The scheduled policy and all three runs survive.
	var plan maintenance.Plan
	data := q("operator", "/api/storage/plan", `{"runs":"1d"}`, 200)
	if err := json.Unmarshal([]byte(data), &plan); err != nil || plan.Report.Retention != (maintenance.Settings{Runs: "1d"}) ||
		plan.Report.Engine != "sqlite" || plan.Report.Runs != 3 || plan.Summary.Runs != 3 || plan.Summary.Applied {
		t.Fatalf("plan: %s (%v)", data, err)
	}
	var report maintenance.Report
	data = q("operator", "/api/storage", "", 200)
	if err := json.Unmarshal([]byte(data), &report); err != nil || report.Retention.KeepLast != 3 ||
		report.Engine != "sqlite" || report.DatabaseBytes == 0 || report.Runs != 3 || len(report.Pipelines) != 1 || report.Pipelines[0].Runs != 3 {
		t.Fatalf("storage: %s (%v)", data, err)
	}
}

func TestPruneRequiresValidRules(t *testing.T) {
	for _, invalid := range []string{"", "-1d", "0s", "5", "1.5d", "900000000d", "1ns"} {
		err := run(t.Context(), []string{"prune", "--db", filepath.Join(t.TempDir(), "missing"), "--apply", "--older-than", invalid}, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "retention") {
			t.Errorf("%q: %v", invalid, err)
		}
	}
	p, err := (maintenance.Settings{Runs: "30d", Logs: "24h"}).Policy()
	if err != nil || p.Runs != 30*24*time.Hour || p.Logs != 24*time.Hour || p.Previews != 0 {
		t.Fatalf("policy: %+v %v", p, err)
	}
}
