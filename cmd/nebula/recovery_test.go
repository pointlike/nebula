package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/insights"
	"nebula/internal/telemetry"
)

// Hold the real log handler after it has emitted its effect but before it
// can return a result. Killing the host here leaves a genuine missing outcome.
type blockingLog struct{}

func (blockingLog) Write(p []byte) (int, error) {
	n, err := os.Stdout.Write(p)
	if string(p) == "effect\n" {
		io.Copy(io.Discard, os.Stdin)
	}
	return n, err
}

func TestInterruptedHost(t *testing.T) {
	if os.Getenv("NEBULA_TEST_CRASH") == "1" {
		if err := run(t.Context(), os.Args[slices.Index(os.Args, "--")+1:], io.Discard, blockingLog{}); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Setenv("NEBULA_TOKEN", "test")
	t.Setenv("NEBULA_RUN_TOKEN", "")
	dir := t.TempDir()
	path, entry := filepath.Join(dir, "run.db"), filepath.Join(dir, "job.ts")
	const source = `import {pipeline,step} from "@nebula/sdk"
	const publish=step("log",{recovery:"repeat",retry:{attempts:3}})
	export default pipeline("release",async()=>{
	  await step("log")("before")
	  await publish("effect")
	  return "done"
	})`
	if err := os.WriteFile(entry, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	crash := func(args []string, active func()) {
		t.Helper()
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestInterruptedHost$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "NEBULA_TEST_CRASH=1")
		cmd.Stderr = os.Stderr
		pipe, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer pipe.Close()
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer cmd.Wait()
		defer cmd.Process.Kill()
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "Nebula coordinator: ") {
				base := strings.TrimPrefix(line, "Nebula coordinator: ")
				if err := run(ctx, []string{"run", "--server", base, "--remote", "--detach", "--id", "cluster", entry}, io.Discard, io.Discard); err != nil {
					t.Fatal(err)
				}
			}
			if line == "effect" {
				if active != nil {
					active()
				}
				return
			}
		}
		t.Fatalf("host exited before effect: %v", scanner.Err())
	}
	cli := func(action, id string) []string { return []string{action, "--db", path, "--id", id, entry} }
	for _, id := range []string{"once", "twice", "canceled"} {
		resume := cli("resume", id)
		crash(cli("run", id), func() {
			if err := run(ctx, resume, io.Discard, io.Discard); !errors.Is(err, engine.ErrConflict) {
				t.Fatalf("live attempt was not protected: %v", err)
			}
		})
		var want error
		switch id {
		case "twice":
			crash(resume, nil)
			want = engine.ErrIndeterminate
		case "canceled":
			db, err := history.Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Heartbeat(ctx, id, nil); err != nil {
				t.Fatal(err)
			}
			if ok, err := db.RequestCancel(ctx, id, 0); err != nil || !ok {
				t.Fatalf("cancel: %t %v", ok, err)
			}
			db.Close()
			want = engine.ErrCanceled
		}
		var logs bytes.Buffer
		for range 2 {
			if err := run(ctx, resume, io.Discard, &logs); !errors.Is(err, want) {
				t.Fatalf("%s: %v", id, err)
			}
		}
		if want == nil && logs.String() != "effect\n" || want != nil && logs.Len() != 0 {
			t.Fatalf("%s: unexpected effects: %q", id, logs.String())
		}
	}

	server := []string{"serve", "--db", path, "--listen", "127.0.0.1:0", "--metrics"}
	crash(server, func() {
		if err := run(ctx, server, io.Discard, io.Discard); !errors.Is(err, engine.ErrConflict) {
			t.Fatalf("second coordinator: %v", err)
		}
	})
	if err := os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	log := notices{make(chan string, 64)}
	wg.Go(func() {
		if err := run(ctx, server, io.Discard, log); err != nil && ctx.Err() == nil {
			t.Error(err)
		}
	})
	var base string
	for finished := false; !finished || base == ""; {
		select {
		case line := <-log.lines:
			if url, ok := strings.CutPrefix(line, "Nebula coordinator: "); ok {
				base = strings.TrimSpace(url)
			}
			finished = finished || strings.HasPrefix(line, `run "cluster" finished`)
		case <-ctx.Done():
			t.Fatal("coordinator did not recover its pinned submission")
		}
	}
	query := coordinatorQuery(t, ctx, base)
	var snapshot telemetry.Snapshot
	raw := query("test", "/api/telemetry", "", 200)
	if json.Unmarshal([]byte(raw), &snapshot) != nil || snapshot.Steps.Recoveries != 1 || snapshot.Steps.Retries != 0 ||
		snapshot.Steps.Attempts != 2 || snapshot.Steps.Indeterminate != 1 || snapshot.Steps.PassedLogical != 1 ||
		snapshot.Steps.Duration.Count != 1 || snapshot.RecoveryRefusals != 0 {
		t.Fatalf("operational counts: %+v", snapshot.Steps)
	}
	if !strings.Contains(query("test", "/metrics", "", 200), "nebula_steps_recoveries_total 1\n") {
		t.Fatal("missing recovery counter")
	}
	for _, id := range []string{"once", "cluster"} {
		var a insights.Analysis
		raw := query("test", "/api/insights/run?id="+id, "", 200)
		if json.Unmarshal([]byte(raw), &a) != nil || a.Status != "passed" || a.Recoveries != 1 || a.Retries != 0 ||
			len(a.Steps) != 2 || a.Steps[0].Attempts != 1 || a.Steps[1].Attempts != 2 || a.Steps[1].Recoveries != 1 {
			t.Fatalf("%s: %s", id, raw)
		}
	}
}
