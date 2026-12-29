package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
)

func TestStandaloneChildOutput(t *testing.T) {
	dir := t.TempDir()
	path, file := filepath.Join(dir, "run.db"), filepath.Join(dir, "job.ts")
	if err := os.WriteFile(file, []byte(`
		import { pipeline, child, step, all } from "@nebula/sdk"
		const count = pipeline("count", async s => { await step("log")(s); return s.split("\n").length })
		const add = pipeline("add", async s => (await child(count, s)) + 1)
		export default pipeline("main", () => all([child(add, "a\nb"), child(count, "x")]))
	`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"run", "--jobs", "1", file},
		{"run", "--db", path, "--id", "r", "--jobs", "1", file},
		{"resume", "--db", path, "--id", "r", file},
	} {
		var out bytes.Buffer
		if err := run(t.Context(), args, &out, io.Discard); err != nil || out.String() != "[3,1]\n" {
			t.Fatalf("%v: output %s, error %v", args, out.String(), err)
		}
	}
}

func TestStandaloneChildResume(t *testing.T) {
	dir := t.TempDir()
	path, file := filepath.Join(dir, "run.db"), filepath.Join(dir, "job.ts")
	if err := os.WriteFile(file, []byte(`
		import { pipeline, child, step } from "@nebula/sdk"
		import { run, signal } from "@nebula/sdk/events"
		const log = step("log")
		const ready = signal("ready", x => x)
		const leaf = pipeline("leaf", async name => {
			await log("leaf " + name)
			const x = await ready({key: name, timeout: "1d"})
			return [run.id, x.data]
		})
		const branch = pipeline("branch", async name => {
			await log("branch")
			return child(leaf, name)
		})
		export default pipeline("parent", async () => {
			await log("parent")
			return child(branch, "item")
		})
	`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	var logs bytes.Buffer
	cli := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := run(ctx, args, &out, &logs); err != nil {
			t.Fatalf("%s: %v", args[0], err)
		}
		return strings.TrimSpace(out.String())
	}
	execute := func(action string) string {
		return cli(action, "--db", path, "--id", "root", "--jobs", "1", file)
	}
	branch := engine.ChildID("root", 3)
	leaf := engine.ChildID(branch, 3)
	first := execute("run")
	var waiting struct {
		Status string
		WakeAt int64
	}
	if json.Unmarshal([]byte(first), &waiting) != nil || waiting.Status != engine.Waiting ||
		waiting.WakeAt <= time.Now().UnixMicro() || waiting.WakeAt == engine.ChildWake {
		t.Fatalf("expected leaf signal deadline, got %s", first)
	}
	if got := execute("resume"); got != first {
		t.Fatalf("early resume changed deadline: %s vs %s", first, got)
	}
	for _, action := range []string{"run", "resume"} {
		if err := run(ctx, []string{action, "--db", path, "--id", leaf, file}, io.Discard, io.Discard); err == nil ||
			!strings.Contains(err.Error(), "reserved") {
			t.Fatalf("accepted reserved child ID for %s: %v", action, err)
		}
	}
	if detail := cli("inspect", "--db", path, "--id", leaf); !strings.Contains(detail, `"waiting"`) {
		t.Fatalf("child not inspectable: %s", detail)
	}
	cli("signal", "--db", path, "--id", "msg", "--key", "item", "--data", "42", leaf, "ready")
	for range 2 {
		if got := execute("resume"); got != `["`+leaf+`",42]` {
			t.Fatalf("parent output: %s", got)
		}
	}
	if got := logs.String(); got != "parent\nbranch\nleaf item\n" {
		t.Fatalf("effects: %q", got)
	}
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for id, want := range map[string]string{"root": "parent\n", branch: "branch\n", leaf: "leaf item\n"} {
		page, err := store.Logs(ctx, id, 0)
		if err != nil || len(page.Logs) != 1 || page.Logs[0].Text != want {
			t.Fatalf("logs for %s: %+v, %v", id, page, err)
		}
	}
}

func TestStandaloneChildWake(t *testing.T) {
	dir := t.TempDir()
	path, file := filepath.Join(dir, "run.db"), filepath.Join(dir, "job.ts")
	if err := os.WriteFile(file, []byte(`
		import { pipeline, child, step } from "@nebula/sdk"
		import { run, signal } from "@nebula/sdk/events"
		const done = signal("done", value => value)
		const leaf = pipeline("leaf", async () => {
			const x = await done({key: "key", timeout: "1h"})
			return x.data + 1
		})
		const sub = pipeline("sub", async () => {
			await done({key: "key", timeout: "1h"})
			return child(leaf)
		})
		export default pipeline("main", async () => {
			const n = await child(sub)
			await step("log")(run.id + " " + n)
			return n
		})
	`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	var out bytes.Buffer
	if err := run(ctx, []string{"run", "--id", "r", "--db", path, file}, &out, io.Discard); err != nil ||
		!strings.Contains(out.String(), `"waiting"`) {
		t.Fatalf("launch %s, %v", out.String(), err)
	}
	// New descendants started on wake must use the captured bundle too.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var logs bytes.Buffer
	var profile engine.Run
	if err := (grants{}).configureRun(&profile, &logs, ""); err != nil {
		t.Fatal(err)
	}
	sub := engine.ChildID("r", 2)
	leaf := engine.ChildID(sub, 3)
	for i, id := range []string{sub, leaf, sub, "r"} {
		if i < 2 {
			_, err := store.SendSignal(ctx, history.Signal{Run: id, ID: "s", Name: "done", Key: "key", Data: []byte("41")})
			if err != nil {
				t.Fatal(err)
			}
		}
		wake, err := store.NextWake(ctx, profile.ResumeKey)
		if err != nil || wake.Metadata == nil || wake.ID != id {
			t.Fatalf("wake %d: %s, %v", i, wake.ID, err)
		}
		var snapshot orchestration.Snapshot
		if err := json.Unmarshal(wake.Metadata, &snapshot); err != nil || snapshot.ChildDepth != []int{1, 2, 1, 0}[i] {
			t.Fatalf("wake %d: depth %d, %v", i, snapshot.ChildDepth, err)
		}
		if i == 1 {
			release, err := store.Claim("r")
			if err != nil {
				t.Fatal(err)
			}
			err = resumeDue(ctx, store, wake, profile, 5*time.Second)
			release()
			if !errors.Is(err, engine.ErrConflict) {
				t.Fatalf("interfered with active parent: %v", err)
			}
			tampered := wake
			snapshot.ChildDepth--
			tampered.Metadata, err = json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			if err := resumeDue(ctx, store, tampered, profile, 5*time.Second); !errors.Is(err, engine.ErrDiverged) {
				t.Fatalf("accepted a changed depth: %v", err)
			}
		}
		var wait *engine.WaitingError
		err = resumeDue(ctx, store, wake, profile, 5*time.Second)
		if i == 0 && !errors.As(err, &wait) || i > 0 && err != nil {
			t.Fatalf("resume %d: %v", i, err)
		}
		if err := resumeDue(ctx, store, wake, profile, 5*time.Second); !errors.Is(err, engine.ErrConflict) {
			t.Fatalf("accepted stale wake %d: %v", i, err)
		}
	}
	if got := logs.String(); got != "r 42\n" {
		t.Fatalf("parent effects: %q", got)
	}
}
