package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
)

// Override the short CI corpus to reproduce one seed or try a range:
// NEBULA_TEST_RECOVERY_SEEDS=42 go test ./internal/orchestration -run '^TestSeededRecovery$' -v
// NEBULA_TEST_RECOVERY_SEEDS=$(seq -s, 1 50) go test ./internal/orchestration -run '^TestSeededRecovery$'
func TestSeededRecovery(t *testing.T) {
	p, err := orchestration.CompileFS(os.DirFS("testdata"), "recovery.ts")
	if err != nil {
		t.Fatal(err)
	}
	seeds := os.Getenv("NEBULA_TEST_RECOVERY_SEEDS")
	if seeds == "" {
		// Dispatch, full and partial completion, suspension, signal receipt,
		// retry authorization, sleep and finish. Include both sides of commits.
		seeds = "17,1,13,6,8,16,32,11,10,22,18,2,9,5"
	}
	for _, s := range strings.Split(seeds, ",") {
		seed, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		t.Run("seed_"+s, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "runs.db")
			synctest.Test(t, func(t *testing.T) {
				runSeededRecovery(t, p, path, rand.New(rand.NewPCG(seed, 18)))
			})
		})
	}
}

var errJournalCut = errors.New("injected journal interruption")

// Lose a write or its acknowledgment exactly once. Count physical results
// rather than completion batches so batching cannot move the selected cut.
type cutHistory struct {
	*history.SQLite
	kind  string
	nth   int
	after bool

	writes, pending int
	outputs         []string
}

func (h *cutHistory) Append(ctx context.Context, id string, version int, e engine.Event) error {
	cut := false
	if e.Kind == h.kind && h.nth > 0 {
		h.nth -= max(1, len(e.Results))
		cut = h.nth <= 0
	}
	if cut && !h.after {
		return errJournalCut
	}
	if err := h.SQLite.Append(ctx, id, version, e); err != nil {
		return err
	}
	h.writes++
	// On the standalone path both dispatches and fired retries authorize
	// their attempts. A timer or signal wait alone never authorizes work.
	h.pending += len(e.Attempts) - len(e.Results)
	for _, result := range e.Results {
		if result.Error == "" {
			h.outputs = append(h.outputs, string(result.Output))
		}
	}
	if cut {
		return errJournalCut
	}
	return nil
}

// Evaluate the DAG in topological order independently of VM delivery.
// Every value identifies the node and its ordered, possibly shared inputs.
func recoveryGraph(r *rand.Rand) (json.RawMessage, []string) {
	n, roots := 6+r.IntN(4), 2+r.IntN(3)
	graph := make([][]int, n)
	values := make([]string, n)
	for i := range graph {
		graph[i] = []int{}
		var inputs []string
		if i >= roots {
			graph[i] = r.Perm(i)[:1+r.IntN(min(3, i))]
			for _, parent := range graph[i] {
				inputs = append(inputs, values[parent])
			}
		}
		values[i] = fmt.Sprintf("%d%v", i, inputs)
	}
	input, _ := json.Marshal(graph)
	release := fmt.Sprintf("%d%v", n, append(values, "approved"))
	return input, append(values, release)
}

func runSeededRecovery(t *testing.T, p *orchestration.Program, path string, r *rand.Rand) {
	input, values := recoveryGraph(r)
	n := len(values) - 1 // The final effect depends on every node, the signal and the timer.
	want, _ := json.Marshal(values[n])
	retry, failures := r.IntN(n), 1+r.IntN(2)
	wantCalls := make([]int, n+1)
	for i := range wantCalls {
		wantCalls[i] = 1
	}
	wantCalls[retry] += failures

	// Distinct powers of two on the virtual clock break completion ties
	// even across chains. The whole first wave takes less than one retry delay.
	delays := r.Perm(n + 1)
	calls := make([]int, n+1)
	var mu sync.Mutex
	var active, peak int
	start := time.Now()
	work := engine.Step2(func(ctx context.Context, i int, inputs []string) (string, error) {
		if i < 0 || i > n {
			return "", fmt.Errorf("unknown node %d", i)
		}
		mu.Lock()
		calls[i]++
		call := calls[i]
		active++
		peak = max(peak, active)
		mu.Unlock()
		defer func() {
			mu.Lock()
			active--
			mu.Unlock()
		}()
		if _, _, attempt := engine.ObservedAttempt(ctx); attempt != call || call > wantCalls[i] {
			t.Errorf("node %d: call %d, attempt %d, budget %d", i, call, attempt, wantCalls[i])
		}
		// Check inputs even on failed attempts and runs that will stop early.
		value := fmt.Sprintf("%d%v", i, inputs)
		if value != values[i] {
			t.Errorf("node %d: got %s, want %s", i, value, values[i])
		}
		if i == n && time.Since(start) < 5*time.Second {
			t.Error("release ran before the durable sleep elapsed")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Microsecond << delays[i]):
		}
		if i == retry && call <= failures {
			return "", errors.New("transient failure")
		}
		return value, nil
	})

	kinds := []string{
		engine.Dispatched, engine.Completed, engine.Completed, // Favor cuts during the parallel graph.
		engine.Fired, engine.Waiting, engine.Signaled, engine.Finished,
	}
	h := &cutHistory{kind: kinds[r.IntN(len(kinds))], nth: 1, after: r.IntN(2) == 1}
	switch h.kind {
	case engine.Completed:
		h.nth += r.IntN(n + 1 + failures)
	case engine.Fired:
		h.nth += r.IntN(1 + failures)
	}
	run := engine.Run{ID: "graph", History: h, Parallelism: 2 + r.IntN(3), Steps: engine.Registry{"work": work}}
	t.Logf("graph=%s jobs=%d delays=%v retryNode=%d failures=%d cut=%s#%d after=%t",
		input, run.Parallelism, delays, retry, failures, h.kind, h.nth, h.after)

	sent := false
	execute := func() (json.RawMessage, error) {
		t.Helper()
		db, err := history.Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		h.SQLite = db
		// Check every successful checkpoint, even on a refused replay.
		prior := h.outputs
		var verified []string
		run.Verify = func(_ context.Context, _ string, out json.RawMessage) error {
			verified = append(verified, string(out))
			return nil
		}
		out, err := p.Execute(t.Context(), input, run)
		run.Resume = true
		if !slices.Equal(verified, prior) {
			t.Fatalf("replayed checkpoints %v, want %v", verified, prior)
		}
		var wait *engine.WaitingError
		if errors.As(err, &wait) && !sent {
			_, err := db.SendSignal(t.Context(), history.Signal{
				Run: run.ID, Name: "approval", Key: "release", ID: "receipt", Data: json.RawMessage(`"approved"`),
			})
			if err != nil {
				t.Fatal(err)
			}
			sent = true
		}
		return out, err
	}
	h.checkRecovery(t, execute, want, calls, wantCalls)
	if h.pending == 0 && (peak < 2 || peak > run.Parallelism) {
		t.Fatalf("peak concurrency %d, want 2..%d", peak, run.Parallelism)
	}
}

// Keep handlers installed across restarts: a missing grant must not mask
// an accidental execution. Both success and refusal must be replay-stable.
func (h *cutHistory) checkRecovery(t *testing.T, execute func() (json.RawMessage, error), want json.RawMessage, calls, wantCalls []int) {
	interrupted := false
	for range 10 {
		out, err := execute()
		var wait *engine.WaitingError
		switch {
		case errors.Is(err, errJournalCut):
			interrupted = true
			t.Logf("interrupted after %d writes, %d pending", h.writes, h.pending)
			if h.pending == 0 {
				continue
			}
			// Even a dispatch whose acknowledgment was lost before the
			// handler started is indistinguishable from an external effect.
			before, writes := slices.Clone(calls), h.writes
			for range 2 {
				_, err := execute()
				if !errors.Is(err, engine.ErrIndeterminate) || !slices.Equal(calls, before) || h.writes != writes {
					t.Fatalf("unsafe resume: %v, calls %v -> %v, writes %d -> %d", err, before, calls, writes, h.writes)
				}
			}
			return
		case errors.As(err, &wait):
			time.Sleep(time.Until(time.UnixMicro(wait.WakeAt)))
		default:
			if err != nil {
				t.Fatal(err)
			}
			if !interrupted || h.pending != 0 || len(h.outputs) != len(wantCalls) {
				t.Fatalf("interrupted=%t, pending=%d, successful checkpoints=%d, want %d", interrupted, h.pending, len(h.outputs), len(wantCalls))
			}
			if string(out) != string(want) || !slices.Equal(calls, wantCalls) {
				t.Fatalf("got %s, calls %v; want %s, calls %v", out, calls, want, wantCalls)
			}
			writes := h.writes
			replay, err := execute()
			if err != nil || string(replay) != string(want) || !slices.Equal(calls, wantCalls) || h.writes != writes {
				t.Fatalf("unstable replay: %s, %v, calls %v, writes %d -> %d", replay, err, calls, writes, h.writes)
			}
			return
		}
	}
	t.Fatal("run did not terminate within ten restarts")
}
