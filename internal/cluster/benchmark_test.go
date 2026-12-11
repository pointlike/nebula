package cluster

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/scheduler"
)

// One fresh durable run per iteration, with one step per single-slot agent.
// Keep authenticated connections warm; time admission through result commit.
func BenchmarkDistributedLoopback(b *testing.B) {
	sizes := []int{1, 10}
	if os.Getenv("NEBULA_BENCH_SCALE") == "large" {
		sizes = append(sizes, 100)
	}
	for _, n := range sizes {
		b.Run(fmt.Sprintf("agents=%d", n), func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "history.db")
			store, err := history.Open(b.Context(), path)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { store.Close() })
			ledger, err := OpenLedger(b.Context(), path)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { ledger.Close() })
			s := scheduler.New(scheduler.Config{})
			h := NewHub(s, ledger, store)
			agents := startBenchmarkAgents(b, h, n)

			run := engine.Run{
				Definition: "loopback", History: store, Scheduler: s, Offer: h.Offer, Parallelism: n,
				Steps: engine.Registry{"echo": func(context.Context, json.RawMessage) (engine.Result, error) {
					return engine.Result{}, errors.New("unexpected local execution")
				}},
			}
			advance := loopbackBatch(n)
			b.ReportAllocs()
			for i := 1; b.Loop(); i++ {
				run.ID = strconv.Itoa(i)
				if err := s.Begin(run.ID, scheduler.Policy{}); err != nil {
					b.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(b.Context(), 30*time.Second)
				out, err := run.Execute(ctx, advance)
				cancel()
				s.End(run.ID)
				if err != nil || string(out) != "null" {
					b.Fatalf("run %s: output %s, error %v", run.ID, out, err)
				}
			}
			b.ReportMetric(float64(b.N)*float64(n)/b.Elapsed().Seconds(), "receipts/s")
			checkBenchmarkReceipts(b, h, agents, run.ID)
		})
	}
}

func loopbackBatch(n int) engine.Advance {
	var turn engine.Turn
	for i := range n {
		id := engine.ID(i + 1)
		turn.Invocations = append(turn.Invocations, engine.Invocation{ID: id, Kind: "step", Name: "echo"})
		turn.Commands = append(turn.Commands, engine.Command{ID: id, Input: json.RawMessage(strconv.Itoa(i))})
	}
	var left int
	return func(results []engine.Result) (engine.Turn, error) {
		if results == nil {
			left = n
			return turn, nil
		}
		for _, r := range results {
			if r.Error != "" || r.Attempt != 1 || !bytes.Equal(r.Output, turn.Commands[r.Invocation-1].Input) {
				return engine.Turn{}, fmt.Errorf("unexpected remote result: %+v", r)
			}
		}
		left -= len(results)
		if left != 0 {
			return engine.Turn{}, nil
		}
		return engine.Turn{Output: json.RawMessage("null")}, nil
	}
}

func startBenchmarkAgents(b *testing.B, h *Hub, n int) map[string]*Agent {
	b.Helper()
	dir := b.TempDir()
	agents := make(map[string]*Agent, n)
	for i := range n {
		id := fmt.Sprintf("worker-%d", i)
		agents[id] = &Agent{
			Key: token(), Dir: filepath.Join(dir, id), Logs: io.Discard,
			Info: scheduler.Agent{ID: id, Handlers: []string{"echo"}, MaxConcurrent: 1,
				Capacity: scheduler.Resources{CPUMillis: 1000}},
			Steps: engine.Registry{"echo": func(_ context.Context, input json.RawMessage) (engine.Result, error) {
				return engine.Result{Output: input}, nil
			}},
		}
	}
	// As in the coordinator, authenticate the claimed agent before upgrade.
	var wg sync.WaitGroup
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/agent", func(w http.ResponseWriter, r *http.Request) {
		a := agents[r.Header.Get("X-Nebula-Agent")]
		if a == nil || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+a.Key)) != 1 {
			http.Error(w, "invalid agent credential", http.StatusUnauthorized)
			return
		}
		wg.Add(1)
		defer wg.Done()
		h.ServeAgent(w, r, "general", []string{"echo"})
	})
	server := httptest.NewServer(mux)
	b.Cleanup(func() {
		// b.Context is canceled before cleanup. Join both ends of each
		// WebSocket: httptest alone doesn't wait for hijacked connections.
		server.Close()
		wg.Wait()
		// No peer will reconnect. Retire the hub's lease-expiry timers.
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, p := range h.peers {
			if p.disconnected != nil {
				p.disconnected.Stop()
			}
		}
	})
	for _, a := range agents {
		a.Server = server.URL
		wg.Go(func() {
			if err := a.Run(b.Context()); err != nil {
				b.Error(err)
			}
		})
	}
	waitForLoopback(b, "registration", func() bool {
		st := h.Scheduler.Stats()
		return st.Agents == n && st.DrainingAgents == 0
	})
	return agents
}

func checkBenchmarkReceipts(b *testing.B, h *Hub, agents map[string]*Agent, run string) {
	b.Helper()
	// Cross-check the last run against both durable stores outside the timer.
	events, err := h.History.Load(b.Context(), run)
	if err != nil {
		b.Fatal(err)
	}
	trace, err := engine.Inspect(events)
	if err != nil || trace.Status != "passed" || len(trace.Nodes) != len(agents) {
		b.Fatalf("run %s: status %q, %d nodes: %v", run, trace.Status, len(trace.Nodes), err)
	}
	seen := make(map[string]bool)
	for _, node := range trace.Nodes {
		id, _, err := h.Ledger.lookup(b.Context(), run, node)
		if err != nil || id == "" || node.AuthorizedAt == 0 || node.CompletedAttempts != 1 ||
			agents[node.Agent] == nil || seen[node.Agent] {
			b.Fatalf("invalid remote authorization for %+v: %v", node, err)
		}
		seen[node.Agent] = true
	}
	// ACK delivery is asynchronous. All agents must retire their spools.
	waitForLoopback(b, "receipt acknowledgments", func() bool {
		for _, a := range agents {
			entries, err := os.ReadDir(filepath.Join(a.Dir, "receipts"))
			if err != nil {
				b.Fatal(err)
			}
			if len(entries) != 0 {
				return false
			}
		}
		return true
	})
}

func waitForLoopback(b *testing.B, phase string, ready func() bool) {
	b.Helper()
	ctx, cancel := context.WithTimeout(b.Context(), 10*time.Second)
	defer cancel()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !ready() {
		if b.Failed() {
			b.FailNow()
		}
		select {
		case <-ctx.Done():
			b.Fatalf("waiting for %s: %v", phase, ctx.Err())
		case <-tick.C:
		}
	}
}
