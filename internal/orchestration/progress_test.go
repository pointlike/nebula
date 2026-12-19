package orchestration_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/runs"
)

func TestProgressAcrossPipelinesAndReplay(t *testing.T) {
	p := compile(t, `
		import { pipeline, step } from "@nebula/sdk"
		import { progress } from "@nebula/sdk/telemetry"
		const work = step("work")
		const nested = pipeline("nested", async () => {
			await work(1)
			for (let i = 0; i <= 5000; i++) progress({completed:i, total:6000, unit:"files"})
			await work(2)
		})
		export default pipeline("export", async () => {
			progress({completed:0, total:2})
			await nested()
			progress({completed:1, total:2})
			return work(3)
		})`)
	ctx := t.Context()
	store, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := runs.Service{Store: store}
	var reports int
	run := engine.Run{ID: "export", Private: true, Steps: engine.Registry{},
		OnProgress: func(_ string, attempt int, _ engine.Progress) {
			if attempt == 0 {
				reports++
			}
		},
	}
	exec, flush, current := s.RecordLive(ctx, &run)
	snapshot := current.Snapshot
	s.Progress = func(string) []runs.Progress { return snapshot() }
	run.Steps["work"] = engine.Step(func(ctx context.Context, i int) (int, error) {
		engine.ReportProgress(ctx, engine.Progress{Completed: 3, Total: 8, Unit: "rows", At: 123})
		d, err := s.Inspect(ctx, run.ID, false)
		if err != nil || len(d.Nodes) < 3 {
			t.Errorf("live inspection: %+v %v", d, err)
			return i, nil
		}
		root, nested, step := d.Nodes[0], d.Nodes[1], d.Nodes[len(d.Nodes)-1]
		if root.Progress == nil || root.Progress.Completed != int64(i/3) || root.Progress.Total != 2 ||
			root.Status != "pending" || root.Timing != nil || d.Executing != 1 {
			t.Errorf("pipeline affected execution: %+v", root)
		}
		if i == 2 {
			if p := nested.Progress; p == nil || p.Completed != 5000 || p.Total != 6000 || p.Unit != "files" || p.At <= 0 {
				t.Errorf("nested progress: %+v", p)
			}
		} else if nested.Progress != nil {
			t.Errorf("unexpected nested progress during work %d: %+v", i, nested.Progress)
		}
		if p := step.Progress; p == nil || p.At < step.StartedAt || p.Completed != 3 || p.Total != 8 || p.Unit != "rows" {
			t.Errorf("handler progress: %+v", p)
		}
		return i, nil
	})
	out, err := p.Execute(exec, nil, run)
	if flushErr := flush(); err != nil || flushErr != nil || string(out) != "3" || reports != 3 || len(snapshot()) != 0 {
		t.Fatalf("out=%s err=%v flush=%v reports=%d snapshot=%+v", out, err, flushErr, reports, snapshot())
	}
	run.Resume, run.Steps = true, nil
	if out, err := p.Execute(ctx, nil, run); err != nil || string(out) != "3" || reports != 3 {
		t.Fatalf("replayed progress: %s %v reports=%d", out, err, reports)
	}
	events, err := store.Load(ctx, run.ID)
	if err != nil || len(events) != 8 { // start, three dispatch/completion pairs, finish
		t.Fatalf("unexpected journal: %d events, %v", len(events), err)
	}
	for _, e := range events {
		if len(e.Observations) != 0 {
			t.Fatal("progress was journaled")
		}
	}
}

func TestProgressOnlyContinuation(t *testing.T) {
	p := compile(t, `
		import { pipeline, step } from "@nebula/sdk"
		import { progress } from "@nebula/sdk/telemetry"
		export default pipeline("job", async () => {
			await Promise.all([
				step("fast")().then(() => progress({completed:1, total:2})),
				step("slow")(),
			])
		})`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	store, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	reported := make(chan struct{})
	run := engine.Run{ID: "parallel", History: store, Steps: engine.Registry{
		"fast": engine.Step(func(context.Context, any) (int, error) { return 1, nil }),
		"slow": engine.Step(func(ctx context.Context, _ any) (int, error) {
			select {
			case <-reported:
				return 2, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}),
	}, Observe: func(o engine.Observation) {
		if o.ID == 1 && o.Progress.Completed == 1 {
			close(reported)
		}
	}}
	for range 2 {
		if _, err := p.Execute(ctx, nil, run); err != nil {
			t.Fatal(err)
		}
		run.Resume, run.Steps = true, nil
	}
	events, err := store.Load(ctx, run.ID)
	if err != nil || len(events) != 5 || events[2].Kind != engine.Completed || events[3].Kind != engine.Completed {
		t.Fatalf("unexpected progress-only journal event: %+v %v", events, err)
	}
}

func TestInvalidProgressBridge(t *testing.T) {
	p := compile(t, `
		import { pipeline } from "@nebula/sdk"
		import { progress } from "@nebula/sdk/telemetry"
		export default pipeline("job", args => {
			if (!args) return progress({completed:0.1, total:2})
			globalThis.__nebulaProgress(...args)
		})`)
	for _, args := range []string{"null", `[2,1]`, `[0,0]`, `[0,9007199254740992]`, `[1.5,2]`, `["1",2]`,
		`[1,2,"bad label"]`, `[1,2,""]`, `[1,2,{}]`} {
		if _, err := p.Run(t.Context(), json.RawMessage(args), nil); err == nil || !strings.Contains(err.Error(), "progress") {
			t.Errorf("invalid progress %s: %v", args, err)
		}
	}
}
