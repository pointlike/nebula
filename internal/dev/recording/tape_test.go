package recording_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nebula/internal/binding"
	"nebula/internal/dev/recording"
	"nebula/internal/engine"
	"nebula/internal/environment"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/scheduler"
)

func journal(t *testing.T) (*history.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "runs.db")
	db, err := history.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, path
}

func load(t *testing.T, path string) *recording.Tape {
	t.Helper()
	tape, err := recording.Load(t.Context(), path, "run")
	if err != nil {
		t.Fatal(err)
	}
	return tape
}

func hash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func TestRecordedVM(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db, path := journal(t)
	program, err := orchestration.Compile("example.ts", `
		import { pipeline, child, step, sleep } from "@nebula/sdk"
		import { signal } from "@nebula/sdk/events"
		const leaf = pipeline("leaf", x => x + 1)
		const done = signal("done", value => value)
		const probe = step("probe", {retry:{attempts:2}, recovery:"repeat"})
		export default pipeline("job", async input => {
			const n = await probe(input)
			await sleep(0)
			const timeout = await done({key:"expired", timeout:0})
			const receipt = await done({key:"private-key", timeout:"1h"})
			return [await child(leaf, n), timeout, receipt]
		})
	`)
	if err != nil {
		t.Fatal(err)
	}
	input := json.RawMessage(`{"value":"private"}`)
	tries := 0
	run := engine.Run{ID: "run", History: db, Private: true, Steps: engine.Registry{
		"probe": engine.Step(func(context.Context, any) (int, error) {
			tries++
			if tries == 1 {
				return 0, errors.New("private retry")
			}
			return 5, nil
		}),
	}}
	var wait *engine.WaitingError
	if _, err := program.Execute(ctx, input, run); !errors.As(err, &wait) {
		t.Fatalf("expected suspension: %v", err)
	}
	// The writer is still open; a reader ignoring the WAL misses this prefix.
	prefix := load(t, path)
	if prefix.Status != "waiting" || prefix.Input != nil || prefix.InputHash != hash(input) ||
		len(prefix.Deliveries) != 3 || len(prefix.Turns) != 4 || len(prefix.Calls) != 4 {
		t.Fatal("wrong waiting prefix or invented input")
	}
	const data = ` { "answer": "<&>" } `
	if _, err := db.SendSignal(ctx, history.Signal{Run: run.ID, Name: "done", Key: "private-key", ID: "receipt", Data: []byte(data)}); err != nil {
		t.Fatal(err)
	}
	run.Resume = true
	output, err := program.Execute(ctx, input, run)
	if err != nil {
		t.Fatal(err)
	}
	tape := load(t, path)
	if tape.Status != "passed" || tape.OutputHash != hash(output) || tape.ID != run.ID ||
		len(tape.Deliveries) != 5 || len(tape.Turns) != 5 || len(tape.Order) != 5 || len(tape.Declarations) != 6 {
		t.Fatalf("wrong run or delivery counts: status=%s turns=%v order=%v", tape.Status, tape.Turns, tape.Order)
	}
	want := []string{"5", "null", `{"status":"timeout"}`, `{"status":"received","data":` + data + `}`, "6"}
	for i, batch := range tape.Deliveries {
		if len(batch) != 1 || batch[0].Invocation != tape.Order[i] || string(batch[0].Output) != want[i] {
			t.Fatalf("wrong delivery %d", i)
		}
	}
	if tries != 2 || tape.Calls[2].Attempts != 2 || tape.Deliveries[0][0].Attempt != 2 {
		t.Fatal("physical retries leaked into logical deliveries")
	}

	// Feed precisely these batches into a fresh VM, including the child's
	// result. No agent, timer, inbox or child supervisor participates.
	vm, err := program.DevVM(ctx, run.ID, input, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	var results []engine.Result
	for i, batch := range tape.Deliveries {
		turn, err := vm.Advance(results)
		if err != nil || len(turn.Commands) != 1 || tape.Turns[i] != (recording.Turn{Declared: len(turn.Invocations), Requested: 1}) {
			t.Fatalf("turn %d: %v", i, err)
		}
		cmd := turn.Commands[0]
		inv := tape.Declarations[cmd.ID-1]
		call := tape.Calls[cmd.ID]
		if why := call.Difference(inv, cmd); why != "" {
			t.Fatalf("turn %d: identical request rejected: %s", i, why)
		}
		cmd.Input = json.RawMessage(`"private-change"`)
		if why := call.Difference(inv, cmd); why == "" || strings.Contains(why, "private") {
			t.Fatalf("turn %d: unsafe or missing difference", i)
		}
		results = batch
	}
	final, err := vm.Advance(results)
	if err != nil || !bytes.Equal(final.Output, output) {
		t.Fatalf("replayed result differs: %v", err)
	}
	sig := tape.Calls[5]
	for _, changed := range []string{`{"key":"changed","timeoutMs":3600000}`, `{"key":"private-key","timeoutMs":3599999}`} {
		if why := sig.Difference(sig.Invocation, engine.Command{ID: sig.ID, Input: []byte(changed)}); why == "" || strings.Contains(why, "private") {
			t.Fatal("unsafe or missing signal difference")
		}
	}
}

func TestParallelFailureSkipsDrainedOutcomes(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db, path := journal(t)
	p, err := orchestration.Compile("job.ts", `
		import {pipeline, step} from "@nebula/sdk"
		const nested = pipeline("nested", () => step("slow")())
		export default pipeline("job", () => Promise.all([nested(), step("fail")()]))
	`)
	if err != nil {
		t.Fatal(err)
	}
	const failure = "private failure"
	_, err = p.Execute(ctx, nil, engine.Run{ID: "run", History: db, Parallelism: 2, Private: true, Steps: engine.Registry{
		"slow": engine.Step(func(ctx context.Context, _ any) (string, error) {
			<-ctx.Done()
			return "undelivered", nil
		}),
		"fail": engine.Step(func(context.Context, any) (int, error) { return 0, errors.New(failure) }),
	}})
	if err == nil || !strings.Contains(err.Error(), failure) {
		t.Fatalf("expected rejection: %v", err)
	}
	tape := load(t, path)
	if tape.Status != "failed" || tape.OutputHash != "" || len(tape.Calls) != 2 || len(tape.Declarations) != 4 ||
		len(tape.Deliveries) != 1 || len(tape.Deliveries[0]) != 1 || tape.Deliveries[0][0].Error != failure {
		t.Fatal("terminal outcomes reached the VM or lost the rejecting result")
	}
	parent := tape.Declarations[1]
	edited := parent
	edited.Name = "private change"
	if why := recording.DeclarationDifference(parent, edited); why == "" || strings.Contains(why, "private") {
		t.Fatal("did not detect enclosing pipeline change safely")
	}
}

func TestMixedTurnDoesNotClaimExactOrder(t *testing.T) {
	db, path := journal(t)
	p, err := orchestration.Compile("job.ts", `
		import { pipeline, all, sleep } from "@nebula/sdk"
		import { signal } from "@nebula/sdk/events"
		const done = signal("done", value => value)
		export default pipeline("job", () => all([done({key:"secret", timeout:0}), sleep(0)]))
	`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Execute(t.Context(), nil, engine.Run{ID: "run", History: db}); err != nil {
		t.Fatal(err)
	}
	tape := load(t, path)
	if len(tape.Order) != 2 || len(tape.Deliveries) != 2 || len(tape.Turns) != 2 ||
		!tape.Turns[0].Ambiguous || tape.Turns[0].Requested != 2 || tape.Turns[1] != (recording.Turn{}) {
		t.Fatalf("wrong mixed turn: %v", tape.Turns)
	}
}

func TestDispatchOrderAndJoinedBatches(t *testing.T) {
	db, path := journal(t)
	dispatch := engine.Event{Kind: engine.Dispatched}
	for i := engine.ID(1); i <= 4; i++ {
		dispatch.Invocations = append(dispatch.Invocations, engine.Invocation{ID: i, Name: "op", Kind: "step"})
		dispatch.Attempts = append(dispatch.Attempts, engine.Attempt{Number: 1, Invocation: 5 - i, InputHash: hash([]byte("null"))})
	}
	result := func(id engine.ID) engine.Result {
		return engine.Result{Invocation: id, Attempt: 1, Output: []byte("null")}
	}
	for i, e := range []engine.Event{
		{Kind: engine.Started}, dispatch,
		{Kind: engine.Completed, Results: []engine.Result{result(2), result(1)}},
		{Kind: engine.Completed, Joined: true, Results: []engine.Result{result(4)}},
		{Kind: engine.Completed, Results: []engine.Result{result(3)}},
		{Kind: engine.Finished, OutputHash: hash([]byte("null"))},
	} {
		if err := db.Append(t.Context(), "run", i, e); err != nil {
			t.Fatal(err)
		}
	}
	tape := load(t, path)
	if !slices.Equal(tape.Order, []engine.ID{4, 3, 2, 1}) ||
		!slices.Equal(tape.Turns, []recording.Turn{{Declared: 4, Requested: 4}, {}}) ||
		len(tape.Deliveries) != 2 || len(tape.Deliveries[0]) != 3 || len(tape.Deliveries[1]) != 1 {
		t.Fatalf("order=%v turns=%v", tape.Order, tape.Turns)
	}
	results := slices.Concat(tape.Deliveries...)
	for i, id := range []engine.ID{2, 1, 4, 3} {
		if results[i].Invocation != id {
			t.Fatal("reordered results in joined delivery")
		}
	}
}

func TestAuthoredPlacementAndPolicies(t *testing.T) {
	db, path := journal(t)
	opts := &scheduler.Options{
		Requires: scheduler.Requirements{Labels: []string{"linux"}},
		Bindings: []binding.Request{{Env: "KEY", Name: "private"}},
		Environment: &environment.Spec{Name: "tools", Image: "alpine", Network: "none",
			Pin: &environment.Pin{Version: 1, Executor: "host", OS: "linux", Arch: "amd64"}},
	}
	inv := engine.Invocation{ID: 1, Kind: "step", Handler: "exec", Name: "build"}
	attempt := engine.Attempt{Invocation: inv.ID, Number: 1, InputHash: hash([]byte("null")), Options: opts,
		Retry: &engine.Retry{Attempts: 2, Jitter: true, When: &engine.RetryWhen{ExitCodes: []int{75}}}, Recovery: "repeat"}
	if err := db.Append(t.Context(), "run", 0, engine.Event{Kind: engine.Started}); err != nil {
		t.Fatal(err)
	}
	if err := db.Append(t.Context(), "run", 1, engine.Event{Kind: engine.Ready, Changes: engine.Changes{Invocations: []engine.Invocation{inv}}, Attempts: []engine.Attempt{attempt}}); err != nil {
		t.Fatal(err)
	}
	tape := load(t, path)
	if len(tape.Deliveries) != 0 {
		t.Fatal("invented a result for a queued command")
	}
	call := tape.Calls[1]
	opts.Environment.Pin = nil
	cmd := engine.Command{ID: inv.ID, Input: []byte("null"), Options: opts, Recovery: "repeat", Retry: attempt.Retry}
	if why := call.Difference(inv, cmd); why != "" {
		t.Fatal(why)
	}
	for _, edit := range []func(*engine.Invocation, *engine.Command){
		func(v *engine.Invocation, _ *engine.Command) { v.Name = "private" },
		func(v *engine.Invocation, _ *engine.Command) { v.Handler = "private" },
		func(v *engine.Invocation, _ *engine.Command) { v.Parent = 2 },
		func(v *engine.Invocation, _ *engine.Command) { v.Control = []engine.ID{2} },
		func(v *engine.Invocation, _ *engine.Command) { v.Data = []engine.ID{2} },
		func(_ *engine.Invocation, c *engine.Command) { c.Retry = &engine.Retry{Attempts: 3} },
		func(_ *engine.Invocation, c *engine.Command) {
			c.Retry = &engine.Retry{Attempts: 2, When: cmd.Retry.When}
		},
		func(_ *engine.Invocation, c *engine.Command) {
			c.Retry = &engine.Retry{Attempts: 2, Jitter: true, When: &engine.RetryWhen{ExitCodes: []int{76}}}
		},
		func(_ *engine.Invocation, c *engine.Command) { c.Recovery = "" },
		func(_ *engine.Invocation, c *engine.Command) { c.Options.Bindings[0].Name = "changed" },
		func(_ *engine.Invocation, c *engine.Command) { c.Options.Environment.Image = "changed" },
		func(_ *engine.Invocation, c *engine.Command) { c.Options.Requires.Labels = nil },
	} {
		v, c := inv, cmd
		c.Options = new(opts.Clone())
		edit(&v, &c)
		if why := call.Difference(v, c); why == "" || strings.Contains(why, "private") {
			t.Fatal("unsafe or missing reason")
		}
	}
}

func TestReadOnlyAndCheckpointValidation(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	if _, err := recording.Load(ctx, path, "run"); err == nil {
		t.Fatal("opened missing database")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created database")
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := recording.Load(ctx, path, "run"); err == nil {
		t.Fatal("accepted empty database")
	}
	if stat, err := os.Stat(path); err != nil || stat.Size() != 0 {
		t.Fatal("installed schema")
	}
	db, path := journal(t)
	p, err := orchestration.Compile("job.ts", `
		import {pipeline, step} from "@nebula/sdk"
		export default pipeline("job", x => step("echo")(x))
	`)
	if err != nil {
		t.Fatal(err)
	}
	input := json.RawMessage(`"private"`)
	_, err = p.Execute(ctx, input, engine.Run{ID: "run", History: db, Steps: engine.Registry{
		"echo": engine.Step(func(_ context.Context, input string) (string, error) { return input, nil }),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if tape := load(t, path); !bytes.Equal(tape.Input, input) {
		t.Fatal("did not recover matching preview")
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
		t.Fatal("reader created sidecars")
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE previews SET value='{"inputs":["bnVsbA=="]}'`); err != nil {
		t.Fatal(err)
	}
	if tape := load(t, path); tape.Input != nil || len(tape.Deliveries) != 1 {
		t.Fatal("trusted a corrupt preview")
	}
	if _, err := raw.Exec(`UPDATE checkpoints SET value='"private-corrupt"'`); err != nil {
		t.Fatal(err)
	}
	if tape, err := recording.Load(ctx, path, "run"); tape != nil || err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("accepted a corrupt checkpoint or leaked a private value")
	}
}
