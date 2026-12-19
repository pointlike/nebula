package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

func TestGroupTimeoutPreservesHostFailure(t *testing.T) {
	p := compile(t, `
		import { pipeline, step } from "@nebula/sdk"
		export default pipeline("group", () => step("unexpected")(), {queueTimeout:"1s", concurrency:{group:"g"}})
	`)
	db := signalStore(t)
	run := engine.Run{History: db, ID: "queued", ApplyPolicy: func(policy engine.RunPolicy) error {
		if policy.QueueTimeoutMs != 1000 || policy.Group != "g" {
			t.Fatalf("group policy: %+v", policy)
		}
		return engine.ErrGroupTimeout
	}}
	if _, err := p.Execute(t.Context(), nil, run); !errors.Is(err, engine.ErrGroupTimeout) {
		t.Fatalf("run error: %v", err)
	}
	events, err := db.Load(t.Context(), run.ID)
	if err != nil || len(events) != 2 || events[1].Issue == nil || events[1].Issue.Kind != "queue-timeout" {
		t.Fatalf("expired group: %+v %v", events, err)
	}
}

func TestPipelineQueueBudget(t *testing.T) {
	// No worker can take "missing". The faster override must expire
	// independently of the default and both errors must be catchable.
	p := compile(t, `
		import { pipeline, sleep, step } from "@nebula/sdk"
		const fallback=step("missing")
		const first=step("missing",{queueTimeout:"10ms",retry:{attempts:3}})
		const recover=async task => { try { await task } catch(err) { return String(err) } }
		export default pipeline("demo",async()=>{
			await sleep(1)
			return Promise.all([recover(fallback()), recover(first())])
		},{queueTimeout:"35ms"})
	`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := scheduler.New(scheduler.Config{})
	if err := s.Begin("", scheduler.Policy{}); err != nil {
		t.Fatal(err)
	}
	defer s.End("")
	run := engine.Run{Scheduler: s, Steps: engine.Registry{"missing": engine.Step(func(context.Context, any) (int, error) { t.Error("unexpected work"); return 0, nil })}}
	start := time.Now()
	out, err := p.Execute(ctx, nil, run)
	if err != nil || time.Since(start) < 35*time.Millisecond || strings.Count(string(out), "queue timeout") != 2 {
		t.Fatalf("output %s err %v", out, err)
	}
	if snap := s.Snapshot(); snap.Total != 0 || len(snap.Active) != 0 {
		t.Fatalf("stranded work: %+v", snap)
	}
}

func TestQueueBudgetMetadataAndInheritance(t *testing.T) {
	p := compile(t, `
		import { pipeline, step, all } from "@nebula/sdk"
		const plain=step("work")
		const limited=step("work",{queueTimeout:"1.25s"})
		const branch=pipeline("branch",()=>plain(),{queueTimeout:"30s"})
		export default pipeline("demo",()=>all([branch(),limited(),step("work",{resources:{cpu:0.5}})()]),{queueTimeout:"2s"})
	`)
	got := make(chan int64, 3)
	run := engine.Run{Steps: engine.Registry{"work": func(ctx context.Context, _ json.RawMessage) (engine.Result, error) {
		got <- engine.Placement(ctx).QueueTimeoutMs
		return engine.Result{Output: json.RawMessage(`true`)}, nil
	}}}
	if out, err := p.Execute(t.Context(), nil, run); err != nil || string(out) != "[true,true,true]" {
		t.Fatalf("%s %v", out, err)
	}
	close(got)
	counts := map[int64]int{}
	for v := range got {
		counts[v]++
	}
	if counts[2000] != 2 || counts[1250] != 1 {
		t.Fatalf("limits: %v", counts)
	}
}
