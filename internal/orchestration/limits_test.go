package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/orchestration"
)

func TestStandalonePipelineLimits(t *testing.T) {
	for _, workload := range []string{
		`all([work(1), work(2)])`,
		`all([child(branch, 1), child(branch, 2)])`,
	} {
		p := compile(t, `
			import { all, child, pipeline, step } from "@nebula/sdk"
			const work = step("work", {resources: {cpu: .25}})
			const branch = pipeline("branch", n => work(n))
			export default pipeline("root", () => `+workload+`, { jobs: 1, timeout: "5s" })
		`)
		synctest.Test(t, func(t *testing.T) {
			for _, jobs := range []int{0, 2} {
				start := time.Now()
				run := engine.Run{Parallelism: jobs, Steps: engine.Registry{
					"work": engine.Step(func(ctx context.Context, n int) (int, error) {
						if deadline, ok := ctx.Deadline(); !ok || deadline.Sub(start) != 5*time.Second {
							t.Errorf("worker deadline: %v", deadline)
						}
						time.Sleep(time.Second)
						return n, nil
					}),
				}}
				out, err := p.Execute(t.Context(), json.RawMessage("null"), run)
				want := 2 * time.Second
				if jobs == 2 {
					want = time.Second
				}
				if err != nil || string(out) != "[1,2]" || time.Since(start) != want {
					t.Fatalf("%s, jobs %d: %s %v after %v", workload, jobs, out, err, time.Since(start))
				}
			}
		})
	}
}

func TestProgrammaticRunTimeout(t *testing.T) {
	p := compile(t, `
		import { pipeline, sleep } from "@nebula/sdk"
		export default pipeline("short", () => sleep("1h"), {timeout: "1.5s"})
	`)
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if _, err := p.Run(t.Context(), nil, nil); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 1500*time.Millisecond {
			t.Fatalf("run after %v: %v", time.Since(start), err)
		}
	})
}

func TestChildLaunchLimits(t *testing.T) {
	parent := orchestration.Snapshot{Jobs: 4, Timeout: time.Minute}
	child, err := parent.Child(json.RawMessage(`{"target":2,"args":[{"jobs":3}],"jobs":1,"timeoutMs":2500}`))
	if err != nil || child.Jobs != 1 || child.Timeout != 2500*time.Millisecond {
		t.Fatalf("child: %+v %v", child, err)
	}
	leaf, err := child.Child(json.RawMessage(`{"target":1,"args":[],"jobs":3,"timeoutMs":8000}`))
	if err != nil || leaf.Jobs != 1 || leaf.Timeout != 2500*time.Millisecond {
		t.Fatalf("leaf exceeded inherited limits: %+v %v", leaf, err)
	}
	if _, err := parent.Child(json.RawMessage(`{"target":2,"args":[],"jobs":0}`)); err == nil {
		t.Fatal("accepted malformed child limits")
	}
}

func TestChildDefinitionNarrowsParentLimits(t *testing.T) {
	p := compile(t, `
		import { all, child, pipeline, step } from "@nebula/sdk"
		const work = step("work")
		const leaf = pipeline("leaf", () => all([work(1), work(2)]), {jobs:1, timeout:"3s"})
		export default pipeline("parent", () => child(leaf), {jobs:2, timeout:"8s"})
	`)
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		out, err := p.Run(t.Context(), nil, engine.Registry{
			"work": engine.Step(func(ctx context.Context, n int) (int, error) {
				if deadline, ok := ctx.Deadline(); !ok || deadline.Sub(start) != 3*time.Second {
					t.Errorf("child deadline: %v", deadline)
				}
				time.Sleep(time.Second)
				return n, nil
			}),
		})
		if err != nil || string(out) != "[1,2]" || time.Since(start) != 2*time.Second {
			t.Fatalf("child: %s %v after %v", out, err, time.Since(start))
		}
	})
}

func TestForgedPipelineLimits(t *testing.T) {
	for _, field := range []string{
		"timeoutMs:0", "timeoutMs:Infinity", "timeoutMs:3153600000001", "queueTimeoutMs:-1",
		"queueTimeoutMs:NaN", "jobs:0", "jobs:1.5", "jobs:1000001",
	} {
		source := `export default Object.defineProperty(() => 1, "__nebulaMetadata", {value:{name:"forged",` + field + `}})`
		s := orchestration.Snapshot{Entry: "main.js", Sources: map[string]string{"main.js": source}}
		if _, err := s.Pin(t.Context()); err == nil {
			t.Errorf("published invalid %s", field)
		}
		if _, err := compile(t, source).Run(t.Context(), nil, nil); err == nil {
			t.Errorf("ran invalid %s", field)
		}
	}
}
