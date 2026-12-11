package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/runs"
)

func TestDurableTimersAndAttempts(t *testing.T) {
	program := compile(t, `
		import { pipeline, step, sleep, all } from "@nebula/sdk"
		const get = step("get", {retry:{attempts:3,delay:"1m",backoff:"exponential"}})
		const check = pipeline("check", async () => {
			await sleep("30s")
			return step("check")()
		})
		export default pipeline("job",async () => {
			sleep("1d")
			const one = get("private input")
			return all([one, check(), one])
		})
	`)
	path := filepath.Join(t.TempDir(), "history.db")
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		var tries, checks int
		steps := engine.Registry{
			"get": engine.Step(func(ctx context.Context, input string) (string, error) {
				tries++
				io.WriteString(engine.LogWriter(ctx, "log", nil), "attempt")
				if tries < 3 {
					return "", errors.New("private failure")
				}
				return input + "!", nil
			}),
			"check": engine.Step(func(context.Context, any) (int, error) { checks++; return checks, nil }),
		}
		run := engine.Run{ID: "retry", Steps: steps, Parallelism: 1, Private: true}
		execute := func() (json.RawMessage, error) {
			t.Helper()
			store, err := history.Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			execution, flush := (runs.Service{Store: store}).Record(ctx, &run)
			out, err := program.Execute(execution, json.RawMessage("null"), run)
			if err := flush(); err != nil {
				t.Fatal(err)
			}
			run.Resume = true
			return out, err
		}
		start := time.Now()
		for i, offset := range []time.Duration{30 * time.Second, 30 * time.Second, time.Minute, 3 * time.Minute} {
			_, err := execute()
			var wait *engine.WaitingError
			if !errors.As(err, &wait) || wait.WakeAt != start.Add(offset).UnixMicro() {
				t.Fatalf("resume %d, want deadline %v, got %v", i, offset, err)
			}
			// Early replay does not move the deadline.
			if i == 0 {
				continue
			}
			time.Sleep(time.Until(start.Add(offset)))
		}
		for range 2 {
			got, err := execute()
			if err != nil || string(got) != `["private input!",1,"private input!"]` || tries != 3 || checks != 1 {
				t.Fatalf("result %s, error %v, tries %d checks %d", got, err, tries, checks)
			}
			run.Steps = nil
		}
		store, err := history.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		detail, err := (runs.Service{Store: store}).Inspect(ctx, run.ID, true)
		if err != nil {
			t.Fatal(err)
		}
		node := detail.Nodes[1]
		if node.Attempts != 3 || len(node.History) != 3 || node.History[0].RetryAt != start.Add(time.Minute).UnixMicro() || node.Status != "passed" {
			t.Fatalf("wrong retry trace: %+v", node)
		}
		body, _ := json.Marshal(detail)
		if strings.Contains(string(body), "private") {
			t.Fatalf("private preview leaked: %s", body)
		}
		page, err := store.Logs(ctx, run.ID, 0)
		if err != nil || len(page.Logs) != 3 || page.Logs[2].Attempt != 3 {
			t.Fatalf("logs %+v, %v", page, err)
		}
	})
}

func TestTimerReleasesSiblingWhileWorkerIsBusy(t *testing.T) {
	p := compile(t, `
		import { pipeline, step, sleep, all } from "@nebula/sdk"
		const fast = pipeline("fast",async()=>{await sleep(5); return step("release")()})
		export default pipeline("job",()=>all([step("slow")(),fast()]))
	`)
	gate := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	out, err := p.Execute(ctx, json.RawMessage("null"), engine.Run{Parallelism: 2, Steps: engine.Registry{
		"slow": engine.Step(func(ctx context.Context, _ any) (int, error) {
			select {
			case <-gate:
				return 1, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}),
		"release": engine.Step(func(context.Context, any) (int, error) { close(gate); return 2, nil }),
	}})
	if err != nil || string(out) != "[1,2]" {
		t.Fatalf("out = %s: %v", out, err)
	}
}

func TestSleepRejectsLiveWorkspace(t *testing.T) {
	p := compile(t, `
		import { pipeline, sleep } from "@nebula/sdk"
		import { workspace } from "@nebula/sdk/build"
		export default pipeline("job",()=>workspace({},async ws=>{
			await ws.exec("write",["make"])
			await sleep("1h")
		}))
	`)
	ctx := t.Context()
	store, err := history.Open(ctx, filepath.Join(t.TempDir(), "run.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var closed int
	run := engine.Run{ID: "scope", History: store, Scopes: map[string]func() *engine.Scope{
		"workspace": func() *engine.Scope {
			return &engine.Scope{
				Steps: engine.Registry{"workspace.exec": engine.Step(func(context.Context, any) (int, error) { return 1, nil })},
				Close: func() error { closed++; return nil },
			}
		},
	}}
	for range 2 {
		_, err := p.Execute(ctx, json.RawMessage("null"), run)
		if err == nil || !strings.Contains(err.Error(), "mutable workspace") || closed != 1 {
			t.Fatalf("suspension = %v, closed = %d", err, closed)
		}
		run.Resume = true
	}
}

func TestRetryDoesNotRepeatAnUnencodableSuccess(t *testing.T) {
	p := compile(t, `
		import { pipeline, step } from "@nebula/sdk"
		const send = step("send", { retry: { attempts: 4, delay: "1h" } })
		export default pipeline("notify", () => send())
	`)
	ctx := t.Context()
	store, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var calls int
	run := engine.Run{ID: "send", History: store, Steps: engine.Registry{
		"send": engine.Step(func(context.Context, any) (chan int, error) {
			calls++
			return make(chan int), nil
		}),
	}}
	for range 2 {
		_, err := p.Execute(ctx, json.RawMessage("null"), run)
		if err == nil || !strings.Contains(err.Error(), "unsupported type") || calls != 1 {
			t.Fatalf("unencodable result: calls = %d, error = %v", calls, err)
		}
		run.Resume = true
	}
}

type loseRetryResult struct{ engine.History }

func (s loseRetryResult) Append(ctx context.Context, id string, version int, e engine.Event) error {
	if e.Kind == engine.Completed && e.Results[0].Attempt == 2 {
		return errors.New("lost second outcome")
	}
	return s.History.Append(ctx, id, version, e)
}

func TestAmbiguousRetryCannotRunAgain(t *testing.T) {
	p := compile(t, `
		import { pipeline, step } from "@nebula/sdk"
		const call = step("send", { retry: { attempts: 5 } })
		export default pipeline("notify", () => call())
	`)
	ctx := t.Context()
	store, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var calls int
	run := engine.Run{ID: "send", History: loseRetryResult{store}, Steps: engine.Registry{
		"send": engine.Step(func(context.Context, any) (int, error) {
			calls++
			if calls == 1 {
				return 0, errors.New("retry")
			}
			return 1, nil
		}),
	}}
	if _, err := p.Execute(ctx, json.RawMessage("null"), run); err == nil || !strings.Contains(err.Error(), "lost second outcome") {
		t.Fatalf("want commit failure, got %v", err)
	}
	run.Resume, run.History = true, store
	if _, err := p.Execute(ctx, json.RawMessage("null"), run); !errors.Is(err, engine.ErrIndeterminate) || calls != 2 {
		t.Fatalf("replayed an ambiguous attempt: calls = %d, error = %v", calls, err)
	}
	for _, failure := range []error{context.Canceled, context.DeadlineExceeded, engine.ErrIndeterminate} {
		calls = 0
		_, err := p.Run(ctx, json.RawMessage("null"), engine.Registry{
			"send": engine.Step(func(context.Context, any) (int, error) { calls++; return 0, failure }),
		})
		if err == nil || calls != 1 {
			t.Fatalf("retried %v: got %d calls, error %v", failure, calls, err)
		}
	}
}
