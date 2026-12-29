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
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
)

func TestProgressParallelAttempts(t *testing.T) {
	program, err := orchestration.Compile("build.ts", `
		import { pipeline, all, step } from "@nebula/sdk"
		import { exec } from "@nebula/sdk/build"
		const check = step("check", {retry: {attempts: 2, delay: 1000}})
		export default pipeline("build", () => all([
			exec("link\n\x1b", {argv: ["private argument"]}),
			check("private input"),
		]))
	`)
	if err != nil {
		t.Fatal(err)
	}
	tries := 0
	hit := &engine.CacheInfo{Status: "hit", Key: "private key", Reason: "private reason"}
	execution := engine.Run{Parallelism: 2, Steps: engine.Registry{
		"exec": func(context.Context, json.RawMessage) (engine.Result, error) {
			time.Sleep(5 * time.Second) // virtual time, across the sibling's retry
			return engine.Result{Output: json.RawMessage("null"), Cache: hit}, nil
		},
		"check": func(context.Context, json.RawMessage) (engine.Result, error) {
			tries++
			if tries == 1 {
				return engine.Result{Cache: hit}, errors.New("private failure")
			}
			return engine.Result{Output: json.RawMessage(`"private result"`)}, nil
		},
	}}
	var logs bytes.Buffer
	enableProgress(&execution, &lockedWriter{out: &logs})
	synctest.Test(t, func(t *testing.T) {
		if _, err := program.Execute(t.Context(), nil, execution); err != nil {
			t.Fatal(err)
		}
	})
	got := logs.String()
	for _, text := range []string{
		`"link\n\x1b" (attempt 1) running`, `"link\n\x1b" (attempt 1) cached (5s)`,
		`"check" (attempt 1) running`, `"check" (attempt 1) failed (`,
		`"check" (attempt 2) running`, `"check" (attempt 2) passed (`,
	} {
		if !strings.Contains(got, text) {
			t.Errorf("missing %q in %q", text, got)
		}
	}
	if strings.Contains(got, "private") || strings.Count(got, "\n") != 6 ||
		strings.Index(got, `"link\n\x1b"`) > strings.Index(got, "attempt 2") {
		t.Fatalf("unexpected progress: %q", got)
	}
}

func TestProgressStandalone(t *testing.T) {
	dir := t.TempDir()
	path, db := filepath.Join(dir, "build.ts"), filepath.Join(dir, "run.db")
	if err := os.WriteFile(path, []byte(`
		import { pipeline, child, step } from "@nebula/sdk"
		import { signal } from "@nebula/sdk/events"
		const log = step("log")
		const leaf = pipeline("leaf", () => log("child"))
		const ready = signal("ready", value => value)
		export default pipeline("main", async () => {
			await log("root")
			await child(leaf)
			const msg = await ready({key: "x", timeout: "1d"})
			await log("received")
			return msg.data.split("\n").length
		})
	`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	var logs, out bytes.Buffer
	execute := func(action string) {
		t.Helper()
		logs.Reset()
		out.Reset()
		if err := run(ctx, []string{action, "--progress", "--db", db, "--id", "r", path}, &out, &logs); err != nil {
			t.Fatal(err)
		}
	}
	execute("run")
	if !strings.Contains(out.String(), `"status":"waiting"`) || strings.Count(logs.String(), `"log" (attempt 1) running`) != 2 ||
		!strings.Contains(logs.String(), "\nroot\n") || !strings.Contains(logs.String(), "\nchild\n") {
		t.Fatalf("waiting: %s, logs: %q", out.String(), logs.String())
	}
	if err := run(ctx, []string{"signal", "--db", db, "--id", "msg", "--key", "x", "--data", `"private\ninput"`, "r", "ready"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	execute("resume")
	if out.String() != "2\n" || !strings.Contains(logs.String(), `"log" (attempt 1) passed (`) ||
		strings.Contains(logs.String(), "private") || strings.Count(logs.String(), "\n") != 3 {
		t.Fatalf("resume: %s, logs: %q", out.String(), logs.String())
	}
	execute("resume")
	if out.String() != "2\n" || logs.Len() != 0 {
		t.Fatalf("replay: %s, logs: %q", out.String(), logs.String())
	}
	store, err := history.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for id, want := range map[string][]string{"r": {"root\n", "received\n"}, engine.ChildID("r", 3): {"child\n"}} {
		page, err := store.Logs(ctx, id, 0)
		if err != nil || len(page.Logs) != len(want) {
			t.Fatalf("dashboard logs for %s: %+v, %v", id, page, err)
		}
		for i, entry := range page.Logs {
			if entry.Text != want[i] {
				t.Fatalf("dashboard log %d for %s: %q", i, id, entry.Text)
			}
		}
	}
}
