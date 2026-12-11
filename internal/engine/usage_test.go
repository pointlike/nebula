package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/resource"
)

func TestUsageAcrossRetriesAndReplay(t *testing.T) {
	db := journal(t)
	run := scheduled(t, db, "local")
	turn := batch(1)
	turn.Commands[0].Retry = &engine.Retry{Attempts: 2}
	var calls int
	run.Steps["echo"] = func(ctx context.Context, input json.RawMessage) (engine.Result, error) {
		calls++
		u := &resource.Usage{CPUSource: resource.Rusage, CPUUs: int64(calls)}
		if calls == 1 {
			return engine.Result{Usage: u}, errors.New("retry")
		}
		return engine.Result{Usage: u, Output: input}, nil
	}
	for range 2 {
		out, err := run.Execute(t.Context(), once(turn))
		if err != nil || string(out) != "0" || calls != 2 {
			t.Fatalf("replay=%t: %s %v, calls=%d", run.Resume, out, err, calls)
		}
		run.Resume = true
	}
	events := load(t, db)
	for i, e := range events {
		if e.Kind == engine.Fired {
			trace, err := engine.Inspect(events[:i+1])
			if err != nil || trace.Nodes[0].Usage != nil {
				t.Fatalf("retry inherited previous usage: %+v, %v", trace, err)
			}
		}
	}
	trace, err := engine.Inspect(events)
	if err != nil {
		t.Fatal(err)
	}
	n := trace.Nodes[0]
	if n.Usage == nil || n.Usage.CPUUs != 2 || len(n.History) != 2 || n.History[0].Usage == nil ||
		n.History[0].Usage.CPUUs != 1 || n.History[1].Usage == nil || *n.History[1].Usage != *n.Usage {
		t.Fatalf("retry accounting: %+v", n)
	}
}

func TestRecoveredReceiptUsage(t *testing.T) {
	db := journal(t)
	run := scheduled(t, fault{History: db, after: engine.Authorized}, "remote")
	run.Offer = func(context.Context, engine.Assignment) (engine.Reservation, error) {
		return engine.Reservation{Start: run.Steps["echo"]}, nil
	}
	if _, err := run.Execute(t.Context(), once(batch(1))); !errors.Is(err, diskError) {
		t.Fatal(err)
	}
	run.Resume, run.History = true, db
	want := resource.Usage{PeakMemorySource: resource.CgroupV2, PeakMemoryBytes: 12345}
	run.Reconcile = func(context.Context, string, engine.Node) (engine.Receipt, error) {
		return engine.Receipt{Output: json.RawMessage("42"), Usage: &want}, nil
	}
	if out, err := run.Execute(t.Context(), once(batch(1))); err != nil || string(out) != "42" {
		t.Fatalf("recovery: %s %v", out, err)
	}
	trace, err := engine.Inspect(load(t, db))
	if err != nil || trace.Nodes[0].Usage == nil || *trace.Nodes[0].Usage != want {
		t.Fatalf("recovered usage: %+v, %v", trace, err)
	}
}
