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

func TestRerunStandalone(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	t.Chdir(dir)
	devWrite(t, "lib.ts", `export const prefix = "private:"`)
	devWrite(t, "main.ts", `
		import { pipeline } from "@nebula/sdk"
		import { run } from "@nebula/sdk/events"
		import { log } from "@nebula/sdk/steps"
		import { prefix } from "./lib.ts"
		export default pipeline("job", async input => {
			await log(prefix + input.message)
			await log("second")
			return [input.message, run.id]
		}, {jobs: 1, timeout: "2m"})
	`)
	var out, logs bytes.Buffer
	cli := func(args ...string) string {
		t.Helper()
		out.Reset()
		logs.Reset()
		if err := run(ctx, args, &out, &logs); err != nil {
			t.Fatalf("%v: %v, logs %s", args, err, logs.String())
		}
		return strings.TrimSpace(out.String())
	}
	const input = ` { "message" : "hello" } `
	cli("run", "main.ts", "--id", "first", "--db", "runs.db", "--previews", "--input", input, "--jobs", "3", "--timeout", "45s")
	store, err := history.Open(ctx, "runs.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	load := func(id string) []engine.Event {
		t.Helper()
		events, err := store.Load(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return events
	}
	first := load("first")
	var snapshot orchestration.Snapshot
	if err := json.Unmarshal(first[0].ResumeData, &snapshot); err != nil || len(snapshot.Sources) != 2 ||
		snapshot.Input != input || snapshot.Jobs != 3 || snapshot.Timeout != 45*time.Second || !snapshot.Previews {
		t.Fatalf("private launch: %+v, %v", snapshot, err)
	}
	if err := os.Remove("lib.ts"); err != nil {
		t.Fatal(err)
	}
	devWrite(t, "main.ts", `throw Error("unexpected local compilation")`)

	for _, selection := range [][]string{{"--failed"}, {"--steps", "1"}, {"--steps", "42"}} {
		args := append([]string{"rerun", "first", "--id", "again"}, selection...)
		if err := run(ctx, args, io.Discard, io.Discard); err == nil || len(load("again")) != 0 {
			t.Fatalf("invalid selection %v created a run: %v", selection, err)
		}
	}
	raw := cli("rerun", "first", "--steps", "3", "--dry-run", "--id", "again")
	var plan engine.RerunPlan
	if json.Unmarshal([]byte(raw), &plan) != nil || plan.Source != "first" || plan.Root != "first" || plan.Mode != "selected" ||
		len(plan.Decisions) != 2 || plan.Decisions[0].Action != "reuse" || plan.Decisions[1].Action != "run" ||
		strings.Contains(raw, "hello") || strings.Contains(raw, "private:") || logs.Len() != 0 || len(load("again")) != 0 {
		t.Fatalf("dry run: %s, logs %q", raw, logs.String())
	}
	if got := cli("rerun", "--steps=3", "first", "--id", "again"); got != `["hello","again"]` || logs.String() != "second\n" {
		t.Fatalf("selected rerun: %s, logs %q", got, logs.String())
	}
	again := load("again")
	if !again[0].Rerun.Equal(&plan.Rerun) || !bytes.Equal(again[0].ResumeData, first[0].ResumeData) || len(load("first")) != len(first) {
		t.Fatal("rerun changed the source or lost its launch settings")
	}
	if got := cli("rerun", "again"); !strings.HasPrefix(got, `["hello","run-`) || !strings.HasSuffix(logs.String(), "private:hello\nsecond\n") {
		t.Fatalf("full rerun: %s, logs %q", got, logs.String())
	}
	var result []string
	if json.Unmarshal(out.Bytes(), &result) != nil || len(result) != 2 || !strings.Contains(logs.String(), result[1]) || load(result[1])[0].Rerun.Root != "first" {
		t.Fatal("generated ID or original family missing")
	}
}

func TestRerunGrantsAndDiagnostics(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, entry, source := filepath.Join(dir, "run.db"), filepath.Join(dir, "main.ts"), filepath.Join(dir, "data")
	devWrite(t, entry, `
		import { input, pipeline } from "@nebula/sdk"
		import { log } from "@nebula/sdk/steps"
		import { snapshot } from "@nebula/sdk/build"
		export default pipeline("job", async args => {
			await log(args.message)
			const value = (await snapshot(".")).digest
			await log(value)
			return value
		}, { inputs: { message: input.string({default: "before"}) } })
	`)
	var out, logs bytes.Buffer
	invoke := func(args ...string) error {
		out.Reset()
		logs.Reset()
		return run(ctx, append(args, "--db", db), &out, &logs)
	}
	objects := filepath.Join(dir, "objects")
	granted := func(args ...string) error {
		return invoke(append(args, "--allow-read", source, "--artifacts", objects)...)
	}
	if err := granted("run", entry, "--id", "source"); err == nil || logs.String() != "before\n" {
		t.Fatalf("expected a failed snapshot after the first step: %v, %q", err, logs.String())
	}
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	devWrite(t, filepath.Join(source, "payload"), "after")
	for _, args := range [][]string{{}, {"--allow-read", t.TempDir(), "--artifacts", objects}, {"--dry-run"}} {
		err := invoke(append([]string{"rerun", "source", "--failed", "--id", "fixed"}, args...)...)
		if !errors.Is(err, engine.ErrDiverged) || logs.Len() != 0 {
			t.Fatalf("mismatched grants %v: %v, %q", args, err, logs.String())
		}
	}
	var digest string
	if err := granted("rerun", "source", "--failed", "--id", "fixed"); err != nil ||
		json.Unmarshal(out.Bytes(), &digest) != nil || !strings.HasPrefix(digest, "sha256:") || logs.String() != digest+"\n" {
		t.Fatalf("failed steps: %v, %q, %q", err, out.String(), logs.String())
	}
	wantLog, wantOutput := logs.String(), out.String()
	if err := os.RemoveAll(source); err != nil {
		t.Fatal(err)
	}
	if err := invoke("resume", entry, "--id", "fixed", "--allow-read", t.TempDir(), "--artifacts", objects); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("resume with a changed read grant: %v", err)
	}
	// No previews were requested. The isolated log must still receive its
	// exact private input, without repeating the now-impossible snapshot.
	if err := granted("rerun", "fixed", "--steps", "4", "--only", "--id", "diagnostic"); err != nil || logs.String() != wantLog || out.String() != "[null]\n" {
		t.Fatalf("diagnostic: %v, %q, %q", err, out.String(), logs.String())
	}
	if err := granted("resume", entry, "--id", "fixed"); err != nil || logs.Len() != 0 || out.String() != wantOutput {
		t.Fatalf("resume of rerun: %v, %q, %q", err, out.String(), logs.String())
	}
}

func TestRerunRequiresTerminalSource(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, entry := filepath.Join(dir, "run.db"), filepath.Join(dir, "main.ts")
	devWrite(t, entry, limitedPipeline)
	if err := run(ctx, []string{"run", entry, "--db", db, "--id", "waiting"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, extra := range [][]string{{}, {"--dry-run"}} {
		args := []string{"rerun", "waiting", "--id", "new", "--db", db}
		if err := run(ctx, append(args, extra...), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "terminal") {
			t.Fatalf("accepted waiting source (%v): %v", extra, err)
		}
	}
	if events, err := store.Load(ctx, "new"); err != nil || len(events) != 0 {
		t.Fatalf("unexpected new journal: %v %v", events, err)
	}
}

func TestRerunRemote(t *testing.T) {
	const plan = `{"source":"source","root":"source","mode":"selected","steps":[2,3],"only":true,"decisions":[]}`
	const accepted = `{"id":"again","status":"accepted"}`
	server := mockFleetCLI(t,
		fleetExchange{"POST /api/rerun", json.RawMessage(`{"source":"source","mode":"selected","steps":[2,3],"only":true,"dryRun":true}`), json.RawMessage(plan)},
		fleetExchange{"POST /api/rerun", json.RawMessage(`{"source":"source","mode":"failed","id":"again"}`), json.RawMessage(accepted)},
	)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"source", "--remote", "--server", server, "--steps", "2,3", "--only", "--dry-run"}, plan},
		{[]string{"--remote", "--failed", "source", "--id", "again"}, accepted},
	} {
		var out bytes.Buffer
		if err := run(t.Context(), append([]string{"rerun"}, tc.args...), &out, io.Discard); err != nil || strings.TrimSpace(out.String()) != tc.want {
			t.Fatalf("%v: %v, %s", tc.args, err, out.String())
		}
	}
}

func TestRerunInvalidFlags(t *testing.T) {
	t.Chdir(t.TempDir())
	server := mockFleetCLI(t)
	for _, args := range [][]string{
		{}, {"one", "two"}, {" "}, {"source", "--id="}, {"source", "--id", "source"},
		{"source", "--id", engine.ChildID("root", 2)}, {"source", "--input", "42"}, {"source", "--jobs", "1"},
		{"source", "--only"}, {"source", "--failed", "--only"}, {"source", "--steps", "2", "--failed"},
		{"source", "--steps="}, {"source", "--steps", "0"}, {"source", "--steps", "-1"}, {"source", "--steps", "2,2"},
		{"source", "--steps", "2", "--steps", "3"},
		{"source", "--steps", "1,"}, {"source", "--steps", "a,3"}, {"source", "--steps", "99999999999999999999"},
		{"source", "--server", server}, {"source", "--remote", "--db", "runs.db"},
		{"source", "--remote", "--allow-read", "host"}, {"source", "--remote", "--allow-exec"},
	} {
		if err := run(t.Context(), append([]string{"rerun"}, args...), io.Discard, io.Discard); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Errorf("did not reject %q before opening history: %v", args, err)
		}
	}
}
