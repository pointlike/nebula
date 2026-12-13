package cluster

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"nebula/internal/engine"
	"nebula/internal/fleet"
	"nebula/internal/history"
	"nebula/internal/pgtest"
	"nebula/internal/release"
	"nebula/internal/scheduler"
)

func inventory(t testing.TB, h *Hub) []fleet.Agent {
	t.Helper()
	all, err := h.Fleet(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func fleetChange(t *testing.T, h *Hub, action string, ids ...string) {
	t.Helper()
	if err := h.FleetAction(t.Context(), action, ids); err != nil {
		t.Fatalf("%s (%d agents): %v", action, len(ids), err)
	}
}

// Use a real handshake and join the handler after disconnection. The
// WebSocket close reason and enrollment secrets are deliberately sensitive.
func enroll(t *testing.T, ctx context.Context, h *Hub, hello frame, health *agentHealth, allowed ...string) (*websocket.Conn, frame, func()) {
	t.Helper()
	if allowed == nil {
		allowed = []string{"echo"}
	}
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		h.ServeAgent(w, r, "general", allowed)
	}))
	t.Cleanup(server.Close)
	header := http.Header{agentHeader: []string{hello.Agent.ID}, "Authorization": []string{"Bearer private-key"}}
	ws, _, err := websocket.Dial(ctx, server.URL, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	if err := wsjson.Write(ctx, ws, hello); err != nil {
		t.Fatal(err)
	}
	var welcome frame
	if err := wsjson.Read(ctx, ws, &welcome); err != nil {
		t.Fatal(err)
	}
	if welcome.Type == "welcome" {
		if err := wsjson.Write(ctx, ws, frame{Type: "ready", Epoch: welcome.Epoch, Health: health}); err != nil {
			t.Fatal(err)
		}
		waitAdoption(t, ctx, func() bool {
			all := inventory(t, h)
			return len(all) > 0 && all[0].ID == hello.Agent.ID && all[0].Connected
		})
	}
	return ws, welcome, func() {
		ws.Close(websocket.StatusNormalClosure, "private-key")
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestFleetLifecycle(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testFleetLifecycle(t, filepath.Join(t.TempDir(), "runs.db")) })
	t.Run("postgres", func(t *testing.T) { testFleetLifecycle(t, pgtest.Path(t)) })
}

func testFleetLifecycle(t *testing.T, path string) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	open := func() *Hub {
		l, err := OpenLedger(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		s := scheduler.New(scheduler.Config{})
		if err := s.Register(scheduler.Agent{ID: "local"}); err != nil {
			t.Fatal(err)
		}
		h := NewHub(s, l, nil)
		if err := h.RestoreHolds(ctx); err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := open()
	build := release.Current()
	hello := frame{Type: "register", Session: token(), Version: 5, Build: &build, Error: "private-key",
		Agent: &scheduler.Agent{ID: "builder", Labels: []string{"linux"}, Handlers: []string{"echo", "denied"}, Pool: "forged", MaxConcurrent: 2}}
	good := &agentHealth{Ready: true, CertExpires: time.Now().Add(time.Hour).UnixMicro()}
	ws, reply, disconnect := enroll(t, ctx, h, hello, good)
	all := inventory(t, h)
	a := all[0]
	if reply.Version != 6 || len(all) != 2 || all[1].ID != "local" || all[1].Version != build.Version ||
		a.ID != "builder" || a.Build == nil || *a.Build != build || a.Version != build.Version || a.Protocol != reply.Version || !a.Healthy || a.State != "available" ||
		a.Pool != "general" || !slices.Equal(a.Handlers, []string{"echo"}) || a.Capacity.CPUMillis != 2000 ||
		a.CertExpires != good.CertExpires || a.LastSeen == 0 || a.Since == 0 || a.Fingerprint == "" {
		t.Fatalf("unexpected negotiated inventory: %+v", all)
	}
	for _, ids := range [][]string{nil, {""}, {"builder", "builder"}, {"builder", "missing"}} {
		if h.FleetAction(ctx, "enter", ids) == nil {
			t.Fatalf("accepted invalid selection %v", ids)
		}
	}
	ids := []string{"builder", "local"}
	fault := errors.New("cursor write failed")
	if err := h.fleetAction(ctx, "enter", ids, nil, func(*sql.Tx) error { return fault }); !errors.Is(err, fault) ||
		h.Scheduler.Stats().DrainingAgents != 0 {
		t.Fatalf("failed transaction leaked into admission: %v", err)
	}
	fleetChange(t, h, "enter", ids...)
	// The callback runs on an idempotent retry too. An unhealthy sample
	// received during the transaction must still prevent the entire exit.
	tick := func(sample *agentHealth) {
		t.Helper()
		at := inventory(t, h)[0].LastSeen
		if err := wsjson.Write(ctx, ws, frame{Type: "heartbeat", Health: sample}); err != nil {
			t.Fatal(err)
		}
		waitAdoption(t, ctx, func() bool { return inventory(t, h)[0].LastSeen > at })
	}
	if err := h.fleetAction(ctx, "enter", ids, nil, func(*sql.Tx) error { return fault }); !errors.Is(err, fault) {
		t.Fatal("idempotent hold skipped transaction callback")
	}
	if err := h.fleetAction(ctx, "exit", ids, nil, func(*sql.Tx) error {
		tick(&agentHealth{Problem: "private-key"})
		return nil
	}); err == nil || h.Scheduler.Stats().DrainingAgents != 2 {
		t.Fatal("stale verification released a batch")
	}
	if a := inventory(t, h)[0]; a.State != "unhealthy" || a.Problem != invalidProblem {
		t.Fatalf("unsanitized health: %+v", a)
	}
	for range 6 {
		tick(good)
		tick(&agentHealth{Problem: spoolProblem})
	}
	tick(&agentHealth{Ready: true, Receipts: 1})
	if a := inventory(t, h)[0]; a.State != "verifying" || a.Receipts != 1 || h.FleetAction(ctx, "exit", ids) == nil {
		t.Fatalf("unacknowledged spool did not block exit: %+v", a)
	}
	tick(good) // ordered after persistence of the preceding health transition
	// Idle heartbeats must not queue behind the only writer.
	if err := h.fleetAction(ctx, "quarantine", ids[:1], nil, func(*sql.Tx) error {
		tick(good)
		tick(good)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	disconnect()
	if err := h.Ledger.Close(); err != nil {
		t.Fatal(err)
	}
	h = open()
	b := inventory(t, h)[0]
	if b.State != "offline" || b.Connected || b.Healthy || !b.Maintenance || !b.Quarantined || b.ManualDrain ||
		b.Running != 0 || b.Build == nil || *b.Build != build || b.Fingerprint != a.Fingerprint || len(b.Events) != 12 || b.Events[11].Kind != "disconnected" {
		t.Fatalf("incorrect restored inventory: %+v", b)
	}
	var data []byte
	if err := h.Ledger.readers.QueryRowContext(ctx, `SELECT info FROM fleet_agents`).Scan(&data); err != nil ||
		strings.Contains(string(data), "private-key") || strings.Contains(string(data), hello.Session) {
		t.Fatalf("unsafe persisted connection metadata: %v", err)
	}
	if h.FleetAction(ctx, "release", ids[:1]) == nil || h.FleetAction(ctx, "exit", ids) == nil || !inventory(t, h)[1].Maintenance {
		t.Fatal("offline release or partial exit")
	}
	fleetChange(t, h, "drain", ids[:1]...)
	hello.Session = token()
	_, _, disconnect = enroll(t, ctx, h, hello, good)
	if a := inventory(t, h)[0]; a.State != "quarantined" || !a.ManualDrain || !a.Maintenance || !a.Draining {
		t.Fatalf("lost hold on registration: %+v", a)
	}
	fleetChange(t, h, "undrain", "builder")
	if a := inventory(t, h)[0]; !a.Quarantined || a.ManualDrain || !a.Draining {
		t.Fatal("undrain cleared quarantine")
	}
	fleetChange(t, h, "release", "builder")
	if a := inventory(t, h)[0]; a.State != "maintenance" || !a.Draining {
		t.Fatal("quarantine release cleared maintenance")
	}
	disconnect()
	// A safe maintenance restart need not wait for session expiration.
	build.Version, hello.Session = "new-build", token()
	_, reply, disconnect = enroll(t, ctx, h, hello, good)
	if b := inventory(t, h)[0]; reply.Resume || b.State != "maintenance" || b.Version != build.Version || b.Fingerprint != a.Fingerprint {
		t.Fatalf("unsafe maintenance restart: %+v", b)
	}
	fleetChange(t, h, "drain", "local")
	fleetChange(t, h, "exit", ids...)
	if all := inventory(t, h); all[0].Draining || !all[1].Draining || !all[1].ManualDrain || all[1].Maintenance {
		t.Fatalf("independent holds lost: %+v", all)
	}
	disconnect()
}

func TestFleetBlockers(t *testing.T) {
	l, history := testLedger(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := scheduler.New(scheduler.Config{})
	h := NewHub(s, l, history)
	hello := frame{Type: "register", Session: token(), Version: 5, Agent: &scheduler.Agent{ID: "builder", Handlers: []string{"echo"}}}
	_, _, disconnect := enroll(t, ctx, h, hello, nil)
	if a := inventory(t, h)[0]; a.Version != "legacy/unknown" || a.Protocol != 5 || !a.Healthy {
		t.Fatalf("legacy connection: %+v", a)
	}
	if err := s.Begin("run", scheduler.Policy{}); err != nil {
		t.Fatal(err)
	}
	defer s.End("run")
	c, err := s.Open(ctx, "run", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Submit([]scheduler.Request{{Invocation: 1, Handler: "echo"}}); err != nil {
		t.Fatal(err)
	}
	leases, err := c.Take()
	if err != nil || len(leases) != 1 {
		t.Fatal("expected reservation", err)
	}
	ids := []string{"builder"}
	fleetChange(t, h, "enter", ids...)
	blocked := func(why string) {
		t.Helper()
		a := inventory(t, h)[0]
		if a.State != "draining" || !slices.Contains(a.Blockers, why) || h.FleetAction(ctx, "exit", ids) == nil {
			t.Fatalf("missing %s blocker: %+v", why, a)
		}
	}
	blocked("active attempts")
	disconnect()
	if a := inventory(t, h)[0]; a.State != "offline" || a.Running != 0 || a.Used != (scheduler.Resources{}) {
		t.Fatalf("offline agent advertised stale work: %+v", a)
	}
	_, reply, disconnect := enroll(t, ctx, h, hello, nil)
	if !reply.Resume || inventory(t, h)[0].Running != 1 {
		t.Fatal("same session lost the reservation")
	}
	pin := leases[0].Pin()
	leases[0].Release()
	blocked("pinned workspaces")
	disconnect()
	h.mu.Lock()
	canReplace := h.replaceable(h.peers["builder"])
	h.mu.Unlock()
	if canReplace {
		t.Fatal("restart would discard a workspace")
	}
	pin.Release()
	_, _, disconnect = enroll(t, ctx, h, hello, nil)
	if a := inventory(t, h)[0]; a.State != "maintenance" {
		t.Fatalf("workspace release did not allow maintenance: %+v", a)
	}
	h.mu.Lock()
	h.records["builder"].LastSeen -= lease.Microseconds()
	h.mu.Unlock()
	if h.FleetAction(ctx, "exit", ids) == nil || inventory(t, h)[0].Healthy {
		t.Fatal("stale connection counted as verified")
	}
	disconnect()
}

func TestFleetQuarantinedAdoption(t *testing.T) {
	l, history := testLedger(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	h := NewHub(scheduler.New(scheduler.Config{}), l, history)
	h.Epoch, h.Authority = 2, func() bool { return true }
	id := token()
	n := engine.Node{Invocation: engine.Invocation{ID: 1, Name: "echo"}, Agent: "builder", Status: engine.Dispatched, Attempts: 1}
	if err := l.authorize(ctx, id, token(), engine.Assignment{Run: "job", Agent: n.Agent, Invocation: n.ID, Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	if err := h.Expect(ctx, "job", engine.Trace{Nodes: []engine.Node{n}}); err != nil {
		t.Fatal(err)
	}
	ids := []string{n.Agent}
	fleetChange(t, h, "quarantine", ids...)
	build := release.Current()
	hello := frame{Type: "register", Session: token(), Epoch: 1, Version: 5, Build: &build, Agent: &scheduler.Agent{ID: n.Agent, Handlers: []string{"echo"}}, Tokens: []string{id}}
	good := &agentHealth{Ready: true}
	ws, reply, disconnect := enroll(t, ctx, h, hello, good)
	defer disconnect()
	if a := inventory(t, h)[0]; !slices.Equal(reply.Tokens, []string{id}) || a.Pending != 1 || !slices.Contains(a.Blockers, "unresolved recovery") || h.FleetAction(ctx, "release", ids) == nil {
		t.Fatalf("adoption not gated: %+v", a)
	}
	if err := wsjson.Write(ctx, ws, frame{Type: "completed", Token: id, Outcome: &outcome{Output: json.RawMessage("42")}}); err != nil {
		t.Fatal(err)
	}
	r, err := h.Reconcile(ctx, "job", n)
	if err != nil || r.Committed == nil || string(r.Output) != "42" {
		t.Fatal("quarantine prevented reconciliation", err)
	}
	r.Committed()
	if h.Scheduler.Stats().DrainingAgents != 1 || h.FleetAction(ctx, "release", ids) == nil {
		t.Fatal("adoption lifted quarantine before spool verification")
	}
	if _, err := h.Offer(ctx, engine.Assignment{Agent: n.Agent, Handler: "echo"}); !errors.Is(err, engine.ErrOfferLost) {
		t.Fatal("new offer reached quarantined agent", err)
	}
	if err := wsjson.Write(ctx, ws, frame{Type: "heartbeat", Health: good}); err != nil {
		t.Fatal(err)
	}
	waitAdoption(t, ctx, func() bool { return len(inventory(t, h)[0].Blockers) == 0 })
	fleetChange(t, h, "release", ids...)
	if h.Scheduler.Stats().DrainingAgents != 0 {
		t.Fatal("verified release did not restore capacity")
	}
}

func thousandAgents(t testing.TB, h *Hub) []string {
	t.Helper()
	ids := make([]string, 1000)
	build := release.Current()
	for i := range ids {
		id := fmt.Sprintf("worker-%04d", len(ids)-i)
		ids[i] = id
		info := scheduler.Agent{ID: id, Pool: "general", Capacity: scheduler.Resources{CPUMillis: 2000}, Handlers: []string{"echo"}, Labels: []string{"linux", "amd64"}}
		if err := h.Scheduler.Register(info); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UnixMicro()
		h.records[id] = &fleet.Agent{
			AgentState: scheduler.AgentState{Agent: info}, Version: build.Version, Build: &build,
			Protocol: 6, Connected: true, Healthy: true, LastSeen: now, Since: now,
			Events: []fleet.Event{{At: now, Kind: "connected"}},
		}
		h.peers[id] = &peer{id: id, registered: true, ready: true, conn: &link{ctx: t.Context()}}
	}
	return ids
}

func TestFleetThousandAgents(t *testing.T) {
	l, history := testLedger(t)
	h := NewHub(scheduler.New(scheduler.Config{}), l, history)
	ids := thousandAgents(t, h)
	fleetChange(t, h, "enter", ids...)
	var holds int
	if err := l.readers.QueryRowContext(t.Context(), `SELECT count(*) FROM holds`).Scan(&holds); err != nil || holds != len(ids) {
		t.Fatalf("bulk hold: %d %v", holds, err)
	}
	all := inventory(t, h)
	if len(all) != len(ids) || all[0].ID != ids[len(ids)-1] || all[len(ids)-1].ID != ids[0] || h.Scheduler.Stats().DrainingAgents != len(ids) {
		t.Fatal("bulk selection missing registrations")
	}
	all[0].Events[0].Kind = "mutated"
	all[0].Labels[0] = "mutated"
	all[0].Build.Version = "mutated"
	fleetChange(t, h, "exit", ids...)
	// Inventory is independent of the database, including its reader pool.
	if err := l.readers.Close(); err != nil {
		t.Fatal(err)
	}
	if a := inventory(t, h)[0]; a.Events[0].Kind != "connected" || a.Labels[0] != "linux" || *a.Build != release.Current() || a.State != "available" {
		t.Fatalf("mutable snapshot: %+v", a)
	}
}

func BenchmarkFleetThousandAgents(b *testing.B) {
	h := NewHub(scheduler.New(scheduler.Config{}), nil, nil)
	thousandAgents(b, h)
	b.ReportAllocs()
	for b.Loop() {
		if len(inventory(b, h)) != 1000 {
			b.Fatal("incomplete inventory")
		}
	}
}
