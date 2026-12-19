package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/local"
	"nebula/internal/resource"
	"nebula/internal/scheduler"
)

// Exercise the real low-priority wire path and the separate durable outcome.
// Cancel a long-lived command as soon as its first sample reaches the hub.
func TestAgentLiveUsageAndSpool(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	dir := t.TempDir()
	ledger, store := testLedger(t)
	s := scheduler.New(scheduler.Config{})
	h := NewHub(s, ledger, store)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeAgent(w, r, "general", []string{"exec"})
	}))
	defer server.Close()
	capacity := scheduler.Resources{CPUMillis: 1000}
	a := Agent{
		Info:  scheduler.Agent{ID: "builder", Handlers: []string{"exec"}, Capacity: capacity},
		Steps: engine.Registry{"exec": local.Runner{TempDir: dir}.Handler("test", true)},
		Dir:   dir, Server: server.URL, Logs: io.Discard,
	}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for len(s.Snapshot().Agents) == 0 {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
	}
	// Check the command's actual environment without printing the key.
	marker := filepath.Join(dir, "identity")
	payload, err := json.Marshal(local.Command{Progress: true, Argv: []string{"sh", "-ec", `
		printf %s "$NEBULA_IDEMPOTENCY_KEY" > "$1"
		printf '2 7 rows\n' >&"$NEBULA_PROGRESS_FD"
		exec sleep 30`, "test", marker}})
	if err != nil {
		t.Fatal(err)
	}
	assign := engine.Assignment{
		Run: "job", Agent: "builder", Handler: "exec", Invocation: 7, Attempt: 2,
		Input: payload, Options: scheduler.Options{Resources: capacity},
	}
	res, err := h.Offer(ctx, assign)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Release()
	job, stop := context.WithCancel(ctx)
	defer stop()
	progress := make(chan engine.Progress, 1)
	job = engine.WithProgressReporter(job, func(p engine.Progress) { progress <- p })
	type completion struct {
		result engine.Result
		err    error
	}
	finished := make(chan completion, 1)
	go func() {
		r, err := res.Start(job, nil)
		finished <- completion{r, err}
	}()
	var samples []LiveUsage
	for len(samples) == 0 {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case c := <-finished:
			t.Fatalf("premature completion: %+v", c)
		case <-tick.C:
			samples = h.LiveUsage("job")
		}
	}
	v := samples[0]
	select {
	case p := <-progress:
		if p.Completed != 2 || p.Total != 7 || p.Unit != "rows" || p.At <= 0 {
			t.Fatalf("unexpected progress: %+v", p)
		}
	case <-ctx.Done():
		t.Fatal("no progress received")
	}
	if len(h.LiveUsage("other")) != 0 || v.Invocation != 7 || v.Agent != "builder" || v.Attempt != 2 ||
		v.Usage.MemorySource != resource.ProcFS || v.Usage.PeakMemorySource != resource.ProcFS ||
		v.Usage.CPUSource != resource.ProcFS || v.Usage.ProcessUs <= 0 {
		t.Fatalf("unexpected live sample: %+v", v)
	}
	stop()
	c := <-finished
	u := c.result.Usage
	if !errors.Is(c.err, context.Canceled) || u == nil || u.CPUSource != resource.Rusage ||
		u.MemorySource != "" || u.ProcessUs < v.Usage.ProcessUs || len(h.LiveUsage("")) != 0 {
		t.Fatalf("canceled result: %+v, %v", u, c.err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "receipts"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("receipt files: %v, %v", entries, err)
	}
	data, err := os.ReadFile(a.path(entries[0].Name()))
	var receipt frame
	if err != nil || json.Unmarshal(data, &receipt) != nil || receipt.Outcome == nil ||
		receipt.Outcome.Usage == nil || *receipt.Outcome.Usage != *u || strings.Contains(string(data), "rows") {
		t.Fatalf("spooled receipt: %s %v", data, err)
	}
	want := engine.IdempotencyKey(engine.WithInvocation(ctx, assign.Run, assign.Invocation))
	if got, err := os.ReadFile(marker); err != nil || string(got) != want || strings.Contains(string(data), want) {
		t.Fatalf("wrong remote identity or key leaked to receipt: %v", err)
	}
}
