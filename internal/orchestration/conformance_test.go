package orchestration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
)

// Project both runtimes onto what an SDK user can observe. Journal events,
// worker completion batches and VM turns aren't part of this contract.
type conformanceResult struct {
	Status, Error string
	Output        any
	ElapsedMs     int64
	Trace         []conformanceNode
	Calls         []conformanceCall
}

type conformanceNode struct {
	engine.Invocation
	Status string
}

type conformanceCall struct {
	ID             engine.ID
	Input          []any
	Attempt        int
	IdempotencyKey string
	ElapsedMs      int64
	Status         string
}

const conformanceDir = "testdata/conformance"

func TestSimulatorConformance(t *testing.T) {
	scenarios := []string{
		"native", "grouped", "failures", "retry", "jitter-🌍", "exhausted", "recovery",
		"signals", "children", "settled", "timers", "race", "backoff", "named", "mapped",
	}
	simulated := simulateInNode(t, scenarios)
	program, err := orchestration.CompileFS(os.DirFS(conformanceDir), "pipeline.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range scenarios {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				got := runConformance(t, program, scenario)
				// Canonicalize JSON objects and omit empty dependency lists.
				sobek, _ := json.MarshalIndent(got, "", "  ")
				node, _ := json.MarshalIndent(simulated[scenario], "", "  ")
				if !bytes.Equal(sobek, node) {
					t.Errorf("Sobek:\n%s\nNode:\n%s", sobek, node)
				}
			})
		})
	}
}

func simulateInNode(t *testing.T, scenarios []string) map[string]conformanceResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	support, err := exec.CommandContext(ctx, "node", "-p", "!!process.features.typescript").Output()
	if err != nil && !errors.Is(err, exec.ErrNotFound) {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(support)) != "true" {
		t.Skip("requires Node with native TypeScript support (22.18+)")
	}

	args := append([]string{conformanceDir + "/simulate.ts"}, scenarios...)
	cmd := exec.CommandContext(ctx, "node", args...)
	cmd.Stderr = os.Stderr
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("simulate: %v", err)
	}
	var simulated map[string]conformanceResult
	if err := json.Unmarshal(data, &simulated); err != nil {
		t.Fatal(err)
	}
	return simulated
}

func runConformance(t *testing.T, program *orchestration.Program, scenario string) conformanceResult {
	t.Helper()
	store := signalStore(t)
	start := time.Now()
	got := conformanceResult{Calls: []conformanceCall{}}
	work := engine.Step2(func(ctx context.Context, label string, failures int) (string, error) {
		_, id, attempt := engine.ObservedAttempt(ctx)
		got.Calls = append(got.Calls, conformanceCall{
			ID: id, Input: []any{label, failures}, Attempt: attempt,
			IdempotencyKey: engine.IdempotencyKey(ctx), ElapsedMs: time.Since(start).Milliseconds(),
		})
		value := fmt.Sprintf("%s:%d", label, attempt)
		if attempt <= failures {
			return "", errors.New(value)
		}
		return value, nil
	})
	// One FIFO worker keeps physical calls in dispatch order like result.calls().
	run := engine.Run{ID: scenario, History: store, Parallelism: 1, Steps: engine.Registry{"work": work}}
	if scenario == "recovery" {
		run.History = loseRetryResult{store}
	}
	input, _ := json.Marshal(scenario)
	for ; ; run.Resume = true {
		out, err := program.Execute(t.Context(), input, run)
		var wait *engine.WaitingError
		if errors.As(err, &wait) {
			if scenario == "signals" && !run.Resume {
				time.Sleep(time.Second)
				_, err := store.SendSignal(t.Context(), history.Signal{
					Run: run.ID, Name: "tests.finished", Key: run.ID, ID: "receipt", Data: json.RawMessage("41"),
				})
				if err != nil {
					t.Fatal(err)
				}
			} else {
				time.Sleep(time.Until(time.UnixMicro(wait.WakeAt)))
			}
			continue
		}
		if scenario == "recovery" && err != nil && strings.Contains(err.Error(), "lost second outcome") {
			run.History = store
			continue
		}
		if scenario == "failures" {
			if err == nil {
				t.Fatal("expected the pipeline to fail")
			}
		} else if err != nil {
			t.Fatal(err)
		} else if err := json.Unmarshal(out, &got.Output); err != nil {
			t.Fatal(err)
		}
		break
	}
	trace := inspect(t, store, run.ID)
	got.Error = strings.TrimPrefix(trace.Error, "pipeline failed: ")
	got.Status, got.ElapsedMs = trace.Status, time.Since(start).Milliseconds()
	for _, n := range trace.Nodes {
		if n.Handler == "" && n.Kind != "signal" && n.Kind != "child" {
			n.Handler = n.Name
		}
		got.Trace = append(got.Trace, conformanceNode{n.Invocation, n.Status})
	}
	for i, call := range got.Calls {
		n := trace.Nodes[call.ID-1]
		got.Calls[i].Status = n.Status
		if len(n.History) != 0 {
			got.Calls[i].Status = n.History[call.Attempt-1].Status
		}
	}
	return got
}
