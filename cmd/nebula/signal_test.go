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
	"nebula/internal/history"
	"nebula/internal/insights"
	"nebula/internal/runs"
)

func TestSignalCLIReplay(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path, entry := filepath.Join(dir, "run.db"), filepath.Join(dir, "job.ts")
	const code = `import {pipeline,step} from "@nebula/sdk"
	import {run,signal} from "@nebula/sdk/events"
	const message=signal("message", value=>value.text)
	const log=step("log")
	export default pipeline("notify",async()=>{
	  await log("request "+run.id)
	  const a=await message({key:"a",timeout:"1d"})
	  const b=await message({key:"b",timeout:"1d"})
	  const c=await message({key:"c",timeout:0})
	  if(a.data!=="private-one" || b.data!=="private-two" || c.status!=="timeout")throw Error("bad delivery")
	  await log("done")
	  return "ok"
	})`
	if err := os.WriteFile(entry, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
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
		t.Helper()
		return cli(action, "--db", path, "--id", "r", "--previews", entry)
	}
	send := func(key, value string) string {
		t.Helper()
		return cli("signal", "--db", path, "--id", "event-"+key, "--key", key, "--data", `{"text":"`+value+`"}`, "r", "message")
	}
	wait := execute("run")
	if !strings.Contains(wait, `"status":"waiting"`) || !strings.Contains(wait, `"reason":"signal"`) ||
		!strings.Contains(send("b", "private-two"), `"accepted"`) {
		t.Fatal(wait)
	}
	if got := execute("resume"); got != wait {
		t.Fatalf("unrelated message changed the waiting run: %s", got)
	}
	send("a", "private-one")
	for range 2 {
		if got := execute("resume"); got != `"ok"` {
			t.Fatalf("result: %s", got)
		}
	}
	if logs.String() != "request r\ndone\n" || !strings.Contains(send("a", "private-one"), `"duplicate"`) {
		t.Fatalf("effects: %q", logs.String())
	}
	db, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	detail, err := (runs.Service{Store: db}).Inspect(ctx, "r", true)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := json.Marshal(detail); err != nil || bytes.Contains(b, []byte("private-")) {
		t.Fatal("signal leaked into previews", err)
	}
	var report insights.Analysis
	raw := cli("insights", "--db", path, "r")
	if json.Unmarshal([]byte(raw), &report) != nil || len(report.Steps) != 2 ||
		report.SignalsReceived != 2 || report.SignalsTimedOut != 1 || report.SignalWaitUs <= 0 ||
		report.ExecutionUs != report.Steps[0].ExecutionUs+report.Steps[1].ExecutionUs {
		t.Fatal(raw)
	}
	var overview insights.Overview
	raw = cli("insights", "--db", path)
	if json.Unmarshal([]byte(raw), &overview) != nil || overview.Totals.SignalWaitUs != report.SignalWaitUs ||
		overview.Totals.SignalsReceived != 2 || overview.Totals.SignalsTimedOut != 1 {
		t.Fatal(raw)
	}
}

func TestSignalWakeOwnership(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path, entry := filepath.Join(dir, "run.db"), filepath.Join(dir, "job.ts")
	if err := os.WriteFile(entry, []byte(`import {pipeline,step} from "@nebula/sdk"
	import {signal} from "@nebula/sdk/events"
	const done=signal("done",value=>value)
	export default pipeline("once",async()=>{
	  const r=await done({key:"k",timeout:"1h"})
	  await step("log")(r.data)
	  return true
	})`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"once", "canceled"} {
		if err := run(ctx, []string{"run", "--id", id, "--db", path, entry}, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	open := func() *history.Store {
		s, err := history.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	a, b := open(), open()
	for _, id := range []string{"canceled", "once"} {
		m := history.Signal{Run: id, Name: "done", Key: "k", ID: "1", Data: json.RawMessage(`"one"`)}
		if _, err := a.SendSignal(ctx, m); err != nil {
			t.Fatal(err)
		}
		w, err := a.NextWake(ctx, "")
		if err != nil || w.ID != id || len(w.Metadata) == 0 {
			t.Fatalf("missing wake for %q: %+v, %v", id, w, err)
		}
		resume := func(s *history.Store) error {
			r := engine.Run{Definition: "cli-v1:", Steps: builtinSteps(io.Discard)}
			return resumeDue(ctx, s, w, r, 10*time.Second)
		}
		if id == "canceled" {
			if ok, err := (runs.Service{Store: b}).Cancel(ctx, id); err != nil || !ok {
				t.Fatal(ok, err)
			}
			if err := resume(a); !errors.Is(err, engine.ErrConflict) && !errors.Is(err, engine.ErrCanceled) {
				t.Fatalf("stale wake after cancellation: %v", err)
			}
			continue
		}
		results := make(chan error, 2)
		go func() { results <- resume(a) }()
		go func() { results <- resume(b) }()
		first, second := <-results, <-results
		if first != nil {
			first, second = second, first
		}
		// If the winner consumed the receipt between the loser's Load and
		// inbox read, the loser sees no work and never attempts a claim.
		var idle *engine.WaitingError
		if first != nil || !(errors.Is(second, engine.ErrConflict) || errors.As(second, &idle)) {
			t.Fatalf("competing wakes: %v, %v", first, second)
		}
	}
	for id, count := range map[string]int{"once": 1, "canceled": 0} {
		page, err := a.Logs(ctx, id, 0)
		if err != nil || len(page.Logs) != count {
			t.Fatalf("effects for %s: %+v, %v", id, page, err)
		}
	}
}

func TestSignalCoordinator(t *testing.T) {
	t.Setenv("NEBULA_TOKEN", "admin")
	t.Setenv("NEBULA_RUN_TOKEN", "runner")
	t.Setenv("REVIEW_KEY", "external")
	path := filepath.Join(t.TempDir(), "runs.db")
	project := filepath.Join("..", "..", "examples", "signals")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	log := notices{make(chan string, 64)}
	wg.Go(func() {
		if err := serve(ctx, []string{"--listen", "127.0.0.1:0", "--project", project, "--db", path, "--metrics"}, log); err != nil && ctx.Err() == nil {
			t.Error(err)
		}
	})
	base := log.expect(t, "Nebula coordinator: ")
	query := coordinatorQuery(t, ctx, base)
	var sources []sourceView
	if err := json.Unmarshal([]byte(query("admin", "/api/sources", "", 200)), &sources); err != nil || len(sources) != 1 {
		t.Fatal(sources, err)
	}
	const direct = `{"id":"one","run":"direct","key":"v1.0","name":"review.completed","data":"approved"}`
	query("runner", "/api/signal", direct, 405)
	query("external", "/api/signal", direct, 401)
	query("admin", "/api/signal", direct, 404)
	query("admin", "/api/signal", `{}`, 422)
	var out bytes.Buffer
	if err := run(ctx, []string{"run", "--server", base, "--remote", "--id", "direct", filepath.Join(project, "release.ts")}, &out, io.Discard); err != nil || !strings.Contains(out.String(), `"waiting"`) {
		t.Fatal(out.String(), err)
	}
	// Exactly 64 KiB after compaction, two bytes over on the wire.
	large := `[ "<` + strings.Repeat("&", (64<<10)-5) + `" ]`
	for i, transport := range [][]string{{"--server", base}, {"--db", path}} {
		args := append([]string{"signal"}, transport...)
		args = append(args, "--id", "large", "--key", "extra", "--data", large, "direct", "other")
		out.Reset()
		if err := run(ctx, args, &out, io.Discard); err != nil || !strings.Contains(out.String(), []string{`"accepted"`, `"duplicate"`}[i]) {
			t.Fatal(out.String(), err)
		}
	}
	const prefix = `{"id":"large","run":"direct","key":"extra","name":"other","data":`
	if got := query("admin", "/api/signal", prefix+large+`}`, 202); !strings.Contains(got, `"duplicate"`) {
		t.Fatal(got)
	}
	query("admin", "/api/signal", prefix+strings.Replace(large, "<", "<<", 1)+`}`, 413)
	endpoint := "/v1/sources/" + sources[0].ID + "/events"
	const event = `{"id":"review-32","type":"review.finished","data":{"runId":"published","version":"v1.0","decision":"approved"}}`
	preview := "/api/sources/" + sources[0].ID + "/test"
	if got := query("admin", preview, `{"payload":`+event+`}`, 200); !strings.Contains(got, `"status":"matched"`) {
		t.Fatal(got)
	}
	if got := query("admin", preview, `{"payload":{"type":"review.finished","data":{}}}`, 200); !strings.Contains(got, `"status":"invalid"`) {
		t.Fatal(got)
	}
	query("external", endpoint, strings.Replace(event, "published", "direct", 1), 422)
	if err := run(ctx, []string{"signal", "--server", base, "--id", "one", "--key", "v1.0", "--data", `"approved"`, "direct", "review.completed"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	log.expect(t, `run "direct" finished`)
	if got := query("admin", "/api/signal", direct, 202); !strings.Contains(got, `"duplicate"`) {
		t.Fatal(got)
	}
	query("admin", "/api/signal", strings.Replace(direct, "approved", "rejected", 1), 409)
	query("admin", "/api/pipelines/signals/release/run", `{"id":"published"}`, 202)
	log.expect(t, `{"runId":"published"`)
	query("external", endpoint, event, 202)
	log.expect(t, `run "published" finished`)
	if got := query("external", endpoint, event, 202); !strings.Contains(got, `"duplicate"`) {
		t.Fatal(got)
	}
	metrics := query("admin", "/metrics", "", 200)
	for _, want := range []string{"nebula_signals_registered_total 2", "nebula_signals_received_total 2", "nebula_steps_attempts_total 2"} {
		if !strings.Contains(metrics, want+"\n") {
			t.Fatalf("missing %q", want)
		}
	}
}
