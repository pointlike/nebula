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
	"nebula/internal/runs"
)

func TestWaitingRunOwnershipAndCancellation(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path, entry, helper := filepath.Join(dir, "runs.db"), filepath.Join(dir, "main.ts"), filepath.Join(dir, "helper.ts")
	if err := os.WriteFile(entry, []byte(`
		import { pipeline, sleep, step } from "@nebula/sdk"
		import { text } from "./helper.ts"
		export default pipeline("notify", async input=>{
			await sleep(100)
			await step("log")(text+input)
			return input
		})
	`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helper, []byte(`export const text="wake: "`), 0600); err != nil {
		t.Fatal(err)
	}
	open := func() *history.Store {
		store, err := history.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close() })
		return store
	}
	a, b := open(), open()
	service := runs.Service{Store: a}
	start := func(id string, grants ...string) int64 {
		t.Helper()
		var out bytes.Buffer
		args := append([]string{"run", "--db", path, "--id", id, "--input", `"one"`}, grants...)
		if err := run(ctx, append(args, entry), &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		var response struct {
			Status string
			WakeAt int64
		}
		if err := json.Unmarshal(out.Bytes(), &response); err != nil || response.Status != engine.Waiting || response.WakeAt == 0 {
			t.Fatalf("start: %s (%v)", out.String(), err)
		}
		return response.WakeAt
	}
	readRoot, objects := t.TempDir(), t.TempDir()
	start("manual", "--allow-read", readRoot, "--artifacts", objects)
	if err := os.Remove(readRoot); err != nil {
		t.Fatal(err)
	}
	start("cancel")
	if ok, err := service.Cancel(ctx, "cancel"); err != nil || !ok {
		t.Fatalf("cancel: %v, %v", ok, err)
	}
	if err := run(ctx, []string{"resume", "--db", path, "--id", "cancel", "--input", `"one"`, entry}, io.Discard, io.Discard); !errors.Is(err, engine.ErrCanceled) {
		t.Fatalf("resume canceled: %v", err)
	}
	due := start("auto")
	// The server has no filesystem grant.
	if err := os.Remove(helper); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(time.UnixMicro(due)))
	wake, err := a.NextWake(ctx, "")
	if err != nil || wake.ID != "auto" || wake.Metadata == nil {
		t.Fatalf("next wake: %+v, %v", wake, err)
	}

	// Two servers read the same due version. Exactly one appends the
	// firing and starts the effect, even if it completes before the other starts.
	results := make(chan error, 2)
	for _, store := range []*history.Store{a, b} {
		go func() {
			run := engine.Run{Definition: "cli-v1:", Steps: builtinSteps(io.Discard)}
			results <- resumeDue(ctx, store, wake, run, 30*time.Second)
		}()
	}
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, engine.ErrConflict) {
		t.Fatalf("owners: %v / %v", first, second)
	}
	page, err := b.Logs(ctx, "auto", 0)
	if err != nil || len(page.Logs) != 1 || page.Logs[0].Text != "wake: one\n" {
		t.Fatalf("effects: %+v, %v", page, err)
	}
	if another, err := b.NextWake(ctx, ""); err != nil || another.ID != "" {
		t.Fatalf("unexpected automatic wake: %#v %v", another, err)
	}
	list, err := service.List(ctx)
	if err != nil || len(list) != 3 {
		t.Fatalf("list: %+v, %v", list, err)
	}
	for _, run := range list {
		detail, err := service.Inspect(ctx, run.ID, true)
		if err != nil || detail.Status != run.Status || run.Status != map[string]string{"auto": "passed", "manual": "waiting", "cancel": "canceled"}[run.ID] {
			t.Fatalf("inconsistent status %+v: %s (%v)", run, detail.Status, err)
		}
		if run.ID == "auto" {
			body, _ := json.Marshal(detail)
			if strings.Contains(string(body), "wake: one") {
				t.Fatalf("detail exposed a private value: %s", body)
			}
		}
	}

	// A matching grant still identifies the wake after the directory is gone.
	// The index is only a hint: the definition still fences it.
	var reader engine.Run
	if err := (grants{buildOptions: buildOptions{allowRead: readRoot, artifacts: objects}}).configureRun(&reader, io.Discard, ""); err != nil {
		t.Fatal(err)
	}
	manual, err := b.NextWake(ctx, reader.ResumeKey)
	if err != nil || manual.ID != "manual" {
		t.Fatalf("matching reader: %+v, %v", manual, err)
	}
	if err := resumeDue(ctx, a, manual, engine.Run{Definition: "cli-v1:"}, time.Second); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("mismatched grant was accepted: %v", err)
	}
	if err := resumeDue(ctx, b, manual, reader, time.Second); err != nil {
		t.Fatalf("granted wake-up: %v", err)
	}
}
