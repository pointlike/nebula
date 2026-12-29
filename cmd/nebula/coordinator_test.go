package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/runs"
	"nebula/internal/scheduler"
)

type notices struct{ lines chan string }

func coordinatorQuery(t *testing.T, ctx context.Context, base string) func(key, url, body string, want int) string {
	return func(key, url, body string, want int) string {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req, err := http.NewRequestWithContext(ctx, method, base+url, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("X-Nebula-Action", "schedule")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("%s %s: expected %d, got %d: %s (%v)", method, url, want, res.StatusCode, raw, err)
		}
		return string(raw)
	}
}

func (n notices) Write(b []byte) (int, error) {
	select {
	case n.lines <- string(b):
	default:
	}
	return len(b), nil
}
func (n notices) expect(t *testing.T, prefix string) string {
	t.Helper()
	timer := time.NewTimer(6 * time.Second)
	defer timer.Stop()
	for {
		select {
		case s := <-n.lines:
			if strings.HasPrefix(s, prefix) {
				return strings.TrimSpace(strings.TrimPrefix(s, prefix))
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for %q", prefix)
		}
	}
}

// Two later bundles finish compiling before the first. The waking run
// must be superseded durably even though it never got to claim its timer.
func TestLatestOrdersByAdmissionAndCancelsQueuedWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		path := filepath.Join(t.TempDir(), "runs.db")
		store, err := history.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		ledger, err := cluster.OpenLedger(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer ledger.Close()
		now := time.Now().UnixMicro()
		prefix := []engine.Event{
			{Kind: engine.Started, Definition: "test"},
			{Kind: engine.Ready, At: now, Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Name: "sleep", Kind: "timer"}}},
				Timers: []engine.Timer{{Invocation: 1, Deadline: now}}},
			{Kind: engine.Waiting, At: now, WakeAt: now, ResumeData: []byte("{}")},
		}
		for i, event := range prefix {
			if err := store.Append(ctx, "wake", i, event); err != nil {
				t.Fatal(err)
			}
		}
		c := &coordinator{ctx: ctx, scheduler: scheduler.New(scheduler.Config{}), store: store, ledger: ledger,
			logs: io.Discard, groups: make(map[string][]*running)}
		first, wake, last := &running{ID: "first"}, &running{ID: "wake"}, &running{ID: "last"}
		c.admitting = []*running{first, wake, last}
		for _, r := range c.admitting {
			if err := c.scheduler.Begin(r.ID, scheduler.Policy{}); err != nil {
				t.Fatal(err)
			}
			r.turn, r.open = make(chan struct{}), make(chan struct{})
		}
		close(first.turn)
		policy := engine.RunPolicy{Group: "branch", Policy: "latest"}
		queued, cancel := context.WithCancel(ctx)
		defer cancel()
		wake.cancel = cancel
		stopped, started := make(chan error, 1), make(chan error, 1)
		go func() { started <- c.policy(ctx, last, policy) }()
		go func() { stopped <- c.finish(queued, wake, reply{err: c.policy(queued, wake, policy)}) }()
		synctest.Wait()
		if err := c.policy(ctx, first, policy); err != nil {
			t.Fatal(err)
		}
		if err := <-stopped; !errors.Is(err, engine.ErrCanceled) {
			t.Fatalf("queued wake: %v", err)
		}
		if events, err := store.Load(ctx, "wake"); err != nil || len(events) != 4 || events[3].Kind != engine.Canceled {
			t.Fatalf("cancellation lost: %v %v", events, err)
		}
		if w, err := store.NextWake(ctx, ""); err != nil || w.ID != "" {
			t.Fatalf("timer still armed: %+v %v", w, err)
		}
		if len(started) != 0 {
			t.Fatal("newest run started before first finished")
		}
		c.finish(ctx, first, reply{})
		if err := <-started; err != nil {
			t.Fatal(err)
		}
	})
}

func TestCancelDuringReceiptCheck(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	c := coordinator{ctx: ctx, scheduler: scheduler.New(scheduler.Config{}), store: store, ledger: ledger, logs: io.Discard}
	r := &running{ID: "recovering"}
	if err := c.scheduler.Begin(r.ID, scheduler.Policy{}); err != nil {
		t.Fatal(err)
	}
	prefix := []engine.Event{
		{Kind: engine.Started, At: 1, Definition: "test"},
		{Kind: engine.Ready, At: 2, Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "publish"}}},
			Attempts: []engine.Attempt{{Invocation: 1, Number: 1, Recovery: "repeat"}}},
		{Kind: engine.Authorized, At: 3, Authorizations: []engine.Authorization{{Invocation: 1, Number: 1, Agent: "worker"}}},
	}
	for i, event := range prefix {
		if err := store.Append(ctx, r.ID, i, event); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.resumeInterrupted(ctx, r.ID, len(prefix)); !errors.Is(err, engine.ErrIndeterminate) {
		t.Fatalf("manual resume bypassed remote receipt check: %v", err)
	}
	check, cancel := context.WithCancel(ctx)
	cancel()
	if err := c.finish(check, r, reply{err: engine.ErrIndeterminate}); !errors.Is(err, engine.ErrCanceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	detail, err := (runs.Service{Store: store}).Inspect(ctx, r.ID, false)
	if err != nil || detail.Status != engine.Canceled || len(detail.Nodes) != 1 {
		t.Fatalf("expected terminal cancellation: %+v, %v", detail, err)
	}
	n := detail.Nodes[0]
	if n.Failure == nil || n.Failure.Kind != "indeterminate" || n.Recoveries != 0 || n.Agent != "worker" {
		t.Fatalf("lost uncertainty or scheduled a repeat: %+v", n)
	}
}

func TestCoordinatorRemoteWorkspace(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "runs.db")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	t.Setenv("NEBULA_TOKEN", "test-admin")
	t.Setenv("NEBULA_AGENT_TOKEN", "test-agent")
	start := func(args ...string) notices {
		log := notices{make(chan string, 32)}
		wg.Go(func() {
			if err := run(ctx, args, io.Discard, log); err != nil && ctx.Err() == nil {
				t.Errorf("%s: %v", args[0], err)
			}
		})
		return log
	}
	src := filepath.Join(dir, "tree")
	if err := os.MkdirAll(filepath.Join(src, "app"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "app", "file"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	server := start("serve", "--db", db, "--listen", "127.0.0.1:0", "--no-local-exec", "--allow-read", src, "--allow-exec", "--artifacts", filepath.Join(dir, "objects"))
	address := server.expect(t, "Nebula coordinator: ")
	t.Setenv("NEBULA_SERVER", address)
	resp, err := http.Get(address + "/api/cluster")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatal("unauthenticated cluster inspection")
	}
	// Even a process with the same grants cannot use standalone resume to
	// claim work that must wait for an agent.
	t.Run("standalone cannot bypass admission", func(t *testing.T) {
		entry := filepath.Join(dir, "pending.ts")
		if err := os.WriteFile(entry, []byte(`
			import {pipeline} from "@nebula/sdk"
			import {exec} from "@nebula/sdk/build"
			export default pipeline("pending", () => exec("check", {argv:["sh","-c","exit 0"]}))
		`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := run(ctx, []string{"run", "--remote", "--detach", "--id", "pending", entry}, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		wait, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		for {
			var data bytes.Buffer
			if err := client(wait, address, "/api/cluster?run=pending", nil, &data); err != nil {
				t.Fatal(err)
			}
			var snapshot struct{ Total int }
			if err := json.Unmarshal(data.Bytes(), &snapshot); err != nil {
				t.Fatal(err)
			}
			if snapshot.Total == 1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		args := []string{"resume", "--db", db, "--id", "pending", "--allow-read", src, "--allow-exec", "--artifacts", filepath.Join(dir, "objects"), entry}
		if err := run(ctx, args, io.Discard, io.Discard); !errors.Is(err, engine.ErrDiverged) {
			t.Fatalf("standalone recovery: %v", err)
		}
		if err := run(ctx, []string{"cancel", "pending"}, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
	})
	state := filepath.Join(dir, "agent")
	worker := start("agent", "--name", "builder", "--labels", "compiler", "--dir", state, "--connect", address, "--allow-exec")
	worker.expect(t, "Agent builder connected")
	entry := filepath.Join(dir, "main.ts")
	if err := os.WriteFile(entry, []byte(`
 import {input, pipeline} from "@nebula/sdk"
 import {snapshot,workspace} from "@nebula/sdk/build"
 export default pipeline("remote",({source})=>workspace(snapshot(source), async ws=>{
   await ws.exec("write",["sh","-ec","grep -q original file; echo changed > file; echo remote-log"])
   await ws.exec("check",["grep","changed","file"])
   return ws.snapshot(["file"])
 },{requires:{labels:["compiler"]}}), {inputs:{source:input.string()}})
 `), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	args := []string{"run", "--id", "remote", "--remote", "--input", `{"source":"app"}`, entry}
	if err := run(ctx, args, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var result struct{ Digest string }
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	query := coordinatorQuery(t, ctx, address)
	if files := query("test-admin", "/api/run-artifact?id=remote", "", 200); !strings.Contains(files, result.Digest) {
		t.Fatalf("output not downloadable without previews: %s", files)
	}
	if data := query("test-admin", "/api/run-artifact?id=remote&digest="+result.Digest, "", 200); !strings.Contains(data, "changed") {
		t.Fatal("wrong output archive")
	}
	query("test-admin", "/api/run-artifact?id=pending&digest="+result.Digest, "", 404)
	target := filepath.Join(dir, "export")
	if err := run(ctx, []string{"export", "--artifacts", filepath.Join(dir, "objects"), result.Digest, target}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "file")); err != nil || string(data) != "changed\n" {
		t.Fatalf("export = %q, err=%v", data, err)
	}
	if matches, _ := filepath.Glob(filepath.Join(state, "work-*")); len(matches) > 0 {
		t.Errorf("workspace leak: %v", matches)
	}
	store, err := history.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service := runs.Service{Store: store}
	detail, err := service.Inspect(ctx, "remote", true)
	if err != nil || detail.Status != "passed" {
		t.Fatalf("unexpected trace: %v %v", detail, err)
	}
	logs, err := store.Logs(ctx, "remote", 0)
	if err != nil || len(logs.Logs) != 2 || logs.Logs[0].Text != "remote-log\n" {
		t.Fatalf("logs: %+v, %v", logs, err)
	}
	if err := run(ctx, args, io.Discard, io.Discard); err == nil {
		t.Fatal("duplicate submission succeeded")
	}
}

func TestRunGroupQueueTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		path := filepath.Join(t.TempDir(), "runs.db")
		store, err := history.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		ledger, err := cluster.OpenLedger(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer ledger.Close()
		now := time.Now().UnixMicro()
		prefix := []engine.Event{
			{Kind: engine.Started, Definition: "test"},
			{Kind: engine.Ready, At: now, Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Name: "sleep", Kind: "timer"}}},
				Timers: []engine.Timer{{Invocation: 1, Deadline: now}}},
			{Kind: engine.Waiting, At: now, WakeAt: now, ResumeData: []byte("{}")},
		}
		for i, event := range prefix {
			if err := store.Append(ctx, "wake", i, event); err != nil {
				t.Fatal(err)
			}
		}
		first := &running{ID: "first"}
		c := &coordinator{ctx: ctx, scheduler: scheduler.New(scheduler.Config{}), store: store, ledger: ledger,
			logs: io.Discard, groups: map[string][]*running{"shared": {first}}}
		r := &running{ID: "wake", resume: true, turn: make(chan struct{}), open: make(chan struct{})}
		if err := c.scheduler.Begin(r.ID, scheduler.Policy{}); err != nil {
			t.Fatal(err)
		}
		c.admitting = []*running{r}
		close(r.turn)
		err = c.policy(ctx, r, engine.RunPolicy{Group: "shared", QueueTimeoutMs: 500})
		if !errors.Is(err, engine.ErrGroupTimeout) || time.Now().UnixMicro()-now != 500000 {
			t.Fatalf("group wait: %v", err)
		}
		if err := c.finish(ctx, r, reply{err: err}); !errors.Is(err, engine.ErrCanceled) {
			t.Fatalf("expired wake: %v", err)
		}
		if w, err := store.NextWake(ctx, ""); err != nil || w.ID != "" {
			t.Fatalf("timer rearmed: %+v %v", w, err)
		}
		if group := c.groups["shared"]; len(group) != 1 || group[0] != first {
			t.Fatalf("damaged group: %+v", group)
		}
	})
}
