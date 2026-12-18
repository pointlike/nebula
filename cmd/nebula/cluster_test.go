package main

import (
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"nebula/internal/scheduler"
)

// Use the stuck pipeline from TestExplainRun to exercise the real admission
// path, including an invocation named "link" whose handler is "exec".
func checkClusterViews(t *testing.T, query func(string, string, string, int) string, viewer string, invocation int) {
	const cluster = "/api/cluster?"
	selection := "&queue=default&selectedRun=stuck&invocation=" + strconv.Itoa(invocation) + "&attempt=1"
	queue := cluster + "view=queues" + selection
	agents := cluster + "view=agents"
	for _, path := range []string{queue, agents} {
		query("invalid-token", path, "", 401)
		query(viewer, path, "", 404)
		query(viewer, path+"&run=other-run", "", 404)
		want := query(viewer, "/api/explain?run=stuck", "", 200)
		if got := query(viewer, path+"&run=stuck", "", 200); got != want {
			t.Fatalf("restricted view changed the run-only response: %s", got)
		}
	}

	type row struct{ ID, Pipeline string }
	type response struct {
		scheduler.Snapshot
		Runs           []row
		History        []queueSample
		Infrastructure *infrastructure
	}
	read := func(path string) response {
		t.Helper()
		var data response
		if err := json.Unmarshal([]byte(query("root", path, "", 200)), &data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	legacy := read(cluster + "run=stuck&limit=1")
	if legacy.Total != 4 || len(legacy.Waiting) != 1 || legacy.Waiting[0].Blocked == nil || legacy.Waiting[0].Step != "" ||
		legacy.At != 0 || legacy.Queues[0].OldestAt != 0 || legacy.History != nil || len(legacy.Runs) != 1 ||
		legacy.Runs[0].Pipeline != "" || legacy.Infrastructure == nil {
		t.Fatalf("legacy response: %+v", legacy)
	}
	for _, path := range []string{cluster + "view=queues", agents + selection} {
		got := read(path)
		if got.At <= 0 || got.At > time.Now().UnixMicro() || len(got.Agents) < 2 || len(got.Queues) != 1 ||
			got.Queues[0].OldestAt == 0 || got.Queues[0].Waiting < 4 || got.Active == nil || got.Waiting == nil ||
			len(got.Waiting) != 0 || got.Selected != nil || got.History != nil ||
			!slices.Contains(got.Runs, row{"stuck", "team/demo"}) || (got.Infrastructure != nil) != (path == agents+selection) {
			t.Fatalf("inventory %s: %+v", path, got)
		}
	}
	got := read(queue + "&offset=1&limit=1")
	if got.Total < 4 || len(got.Waiting) != 1 || got.Waiting[0].Reason == "" || got.Waiting[0].Blocked != nil ||
		got.History == nil || got.Infrastructure != nil {
		t.Fatalf("queue detail: %+v", got)
	}
	if w := got.Selected; w == nil || w.Step != "link" || w.Handler != "exec" || w.Run != "stuck" ||
		w.Invocation != invocation || w.Blocked["hidden-agent"] != "missing label: hidden-label" {
		t.Fatalf("selected invocation: %+v", w)
	}
	if got := read(queue + "&offset=1000000"); len(got.Waiting) != 0 || got.Total < 4 || got.Selected == nil {
		t.Fatalf("selection disappeared past end of page: %+v", got)
	}
}

func TestQueueHistory(t *testing.T) {
	var h queueHistory
	now := time.Now().UnixMicro()
	if got := h.recent("unknown", now); got == nil || len(got) != 0 {
		t.Fatalf("empty history: %+v", got)
	}
	record := func(at int64, queued int) {
		h.record(at, []scheduler.QueueState{
			{Name: "bulk", Waiting: queued, Running: 2},
			{Name: "default", Waiting: 77},
		})
	}
	for i := range queueSamples + 3 {
		record(now, i)
		now += sampleInterval.Microseconds()
	}
	got := h.recent("bulk", now)
	if len(got) != queueSamples {
		t.Fatalf("got %d samples", len(got))
	}
	for i, point := range got {
		want := queueSample{At: now - int64(queueSamples-i)*sampleInterval.Microseconds(), Running: 2, Queued: i + 3}
		if point != want {
			t.Fatalf("sample %d: %+v, want %+v", i, point, want)
		}
	}
	now += queueWindow.Microseconds()
	record(now, 4)
	record(now+17_500_000, 5)
	if got := h.recent("bulk", now); len(got) != 1 || got[0].At != now || got[0].Queued != 4 {
		t.Fatalf("expired or future sample: %+v", got)
	}
	if got := h.recent("default", now+18_000_000); len(got) != 2 || got[1].At != now+17_500_000 || got[1].Queued != 77 {
		t.Fatalf("expected a real sampling gap: %+v", got)
	}
}
