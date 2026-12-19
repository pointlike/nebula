package cluster

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/resource"
)

func TestBoundedSamplingAndControlBackpressure(t *testing.T) {
	var s sampler
	for i := range maxReports + 1 {
		s.add(&probe{token: strconv.Itoa(i), read: func() resource.Usage { return resource.Usage{} }})
	}
	first, next := s.sample(), s.sample()
	if len(first) != maxReports || len(next) != maxReports || next[0].Token != strconv.Itoa(maxReports) {
		t.Fatal("sampling was unbounded or starved a process")
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	l := &link{ctx: ctx, stop: stop, control: make(chan frame, 1), reports: make(chan []report)}
	l.send(frame{Type: "completed"})
	a := Agent{conn: l}
	a.sendUsage(first)
	if ctx.Err() != nil || (<-l.control).Type != "completed" {
		t.Fatal("sample displaced control or fenced the connection")
	}
}

func TestProgressOnlyForActiveAttempt(t *testing.T) {
	var s sampler
	ctx, stop := s.withProgress(t.Context(), "active")
	if len(s.sample()) != 0 {
		t.Fatal("sampling a handler before its first report")
	}
	for i := range 10000 {
		engine.ReportProgress(ctx, engine.Progress{Completed: int64(i), Total: 10000})
	}
	batch := s.sample()
	stop()
	engine.ReportProgress(ctx, engine.Progress{Total: 7})
	if len(batch) != 1 || batch[0].Progress.Completed != 9999 || len(s.sample()) != 0 {
		t.Fatalf("progress was not coalesced or removed: %+v", batch)
	}

	var received []engine.Progress
	o := &offer{started: true, progress: engine.WithProgressReporter(t.Context(), func(p engine.Progress) {
		received = append(received, p)
	})}
	peer := &peer{pending: map[string]*offer{"active": o, "bound": {started: true}}}
	h := &Hub{}
	batch[0].Progress.At = 100
	h.recordUsage(peer, batch)
	h.recordUsage(peer, batch) // unchanged heartbeat
	for _, token := range []string{"unknown", "bound", "active"} {
		h.recordUsage(peer, []report{{Token: token, Progress: engine.Progress{At: 50, Total: 1}}})
	}
	o.received = true
	batch[0].Progress.At++
	h.recordUsage(peer, batch)
	if len(received) != 1 || received[0].At <= 100 || received[0].Completed != 9999 {
		t.Fatalf("unexpected deliveries: %+v", received)
	}
}

func TestInvalidUsageDoesNotAffectControlOrCompletion(t *testing.T) {
	var m frame
	if err := json.Unmarshal([]byte(`{"type":"heartbeat","reports":[{"usage":{"cpuUs":"unknown"}}]}`), &m); err != nil ||
		m.Type != "heartbeat" || len(m.Reports) != 0 {
		t.Fatalf("malformed stats broke a heartbeat: %+v, %v", m, err)
	}
	h := &Hub{}
	if err := json.Unmarshal([]byte(`{"type":"completed","outcome":{"output":42,"usage":{"cpuUs":"unknown"}}}`), &m); err != nil {
		t.Fatal(err)
	}
	if result, err := h.decode(t.Context(), "exec", *m.Outcome); err != nil || string(result.Output) != "42" || result.Usage != nil {
		t.Fatalf("malformed stats broke a completion: %+v %v", result, err)
	}
	result, err := h.decode(t.Context(), "exec", outcome{
		Output: json.RawMessage("null"),
		Usage:  &resource.Usage{CPUSource: "bad agent data"},
	})
	if err != nil || string(result.Output) != "null" || result.Usage != nil {
		t.Fatalf("bad metadata affected the result: %+v, %v", result, err)
	}
}

func TestEmbeddedProbeRemovedWhileSampling(t *testing.T) {
	h := &Hub{}
	entered, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	remove := h.local.add(&probe{
		latest: LiveUsage{Run: "one", Invocation: 1, Attempt: 1, Agent: "local"},
		read: func() resource.Usage {
			close(entered)
			<-resume
			return resource.Usage{MemoryBytes: 123, MemorySource: resource.ProcFS}
		},
	})
	go func() { h.local.sample(); close(done) }()
	<-entered
	remove() // Wait and cleanup must not have to wait for a read.
	close(resume)
	<-done
	if got := h.LiveUsage(""); len(got) != 0 {
		t.Fatalf("late sample resurrected completed work: %+v", got)
	}
}
