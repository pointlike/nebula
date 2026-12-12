package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/maintenance"
	"nebula/internal/resource"
	"nebula/internal/scheduler"
)

// Exercise the actual transport, including an outcome arriving after the
// coordinator restarts. A following control response serves as a barrier.
func TestReconnectOnlyAcceptsUnexpiredOwnedReceipt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ledger, store := testLedger(t)
	owner, stale := token(), token()
	options := scheduler.Options{Concurrency: scheduler.Concurrency{Group: "deploy", Limit: 1}}
	n := engine.Node{Invocation: engine.Invocation{ID: 1, Name: "echo"}, Agent: "builder", Status: engine.Dispatched, Attempts: 1, Options: &options}
	for run, id := range map[string]string{"active": owner, "expired": stale} {
		a := engine.Assignment{Agent: n.Agent, Run: run, Invocation: n.ID, Attempt: 1}
		if err := ledger.authorize(ctx, id, token(), a); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ledger.db.ExecContext(ctx, "UPDATE leases SET expires=0 WHERE token=?", stale); err != nil {
		t.Fatal(err)
	}
	hub := NewHub(scheduler.New(scheduler.Config{}), ledger, store)
	for _, run := range []string{"active", "expired"} {
		if err := hub.Expect(ctx, run, engine.Trace{Nodes: []engine.Node{n}}); err != nil {
			t.Fatal(err)
		}
	}
	if owners := hub.PermitOwners(); len(owners) != 1 || !owners["active"] {
		t.Fatalf("only the unexpired permit must get a startup slot: %v", owners)
	}
	if _, err := hub.Reconcile(ctx, "expired", n); !errors.Is(err, engine.ErrIndeterminate) || !errors.Is(err, engine.ErrOutcomeLost) {
		t.Fatalf("expired receipt: %v", err)
	}
	s := hub.Scheduler
	if err := s.Register(scheduler.Agent{ID: "local", Handlers: []string{"echo"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Begin("next", scheduler.Policy{}); err != nil {
		t.Fatal(err)
	}
	defer s.End("next")
	waiter, err := s.Open(ctx, "next", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := waiter.Submit([]scheduler.Request{{Handler: "echo", Invocation: 1, Options: options}}); err != nil {
		t.Fatal(err)
	}
	if snap := s.Snapshot(); len(snap.Waiting) != 1 || snap.Waiting[0].Reason != "concurrency group limit" {
		t.Fatalf("pending receipt lost permit: %+v", snap)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hub.ServeAgent(w, r, "general", []string{"echo"}) }))
	defer server.Close()
	usage := &resource.Usage{CPUSource: resource.Rusage, CPUUs: 1123}
	send := func(ws *websocket.Conn, id, output string) {
		t.Helper()
		if err := wsjson.Write(ctx, ws, frame{Type: "completed", Outcome: &outcome{Output: json.RawMessage(output), Usage: usage}, Token: id}); err != nil {
			t.Fatal(err)
		}
	}
	wrong := connectPeer(t, ctx, server.URL, "stranger", token())
	send(wrong, owner, "0")
	wrong.Close(websocket.StatusNormalClosure, "")
	right := connectPeer(t, ctx, server.URL, "builder", token())
	defer right.Close(websocket.StatusNormalClosure, "")
	send(right, stale, "0")
	send(right, owner, "42")
	send(right, owner, "43")
	got, err := hub.Reconcile(ctx, "active", n)
	if err != nil || string(got.Output) != "42" || got.Usage == nil || *got.Usage != *usage {
		t.Fatalf("receipt %+v err=%v", got, err)
	}
	grants, err := waiter.Take()
	if err != nil || len(grants) != 1 {
		t.Fatalf("permit not released after receipt: %v %v", grants, err)
	}
	grants[0].Release()
	if _, err := hub.Reconcile(ctx, "active", n); !errors.Is(err, engine.ErrIndeterminate) || errors.Is(err, engine.ErrOutcomeLost) {
		t.Fatalf("duplicate settled twice: %v", err)
	}
	got.Committed()
	var ack frame
	if err := wsjson.Read(ctx, right, &ack); err != nil || ack.Type != "ack" || ack.Token != owner {
		t.Fatalf("ack: %+v %v", ack, err)
	}
}

func connectPeer(t *testing.T, ctx context.Context, address, id, session string) *websocket.Conn {
	t.Helper()
	ws, _, err := websocket.Dial(ctx, address, &websocket.DialOptions{HTTPHeader: http.Header{"X-Nebula-Agent": []string{id}}})
	if err != nil {
		t.Fatal(err)
	}
	hello := frame{Type: "register", Version: protocol, Agent: &scheduler.Agent{ID: id, Handlers: []string{"echo"}}, Session: session}
	if err := wsjson.Write(ctx, ws, hello); err != nil {
		t.Fatal(err)
	}
	var reply frame
	if err := wsjson.Read(ctx, ws, &reply); err != nil || reply.Type != "welcome" {
		t.Fatalf("welcome: %+v %v", reply, err)
	}
	if err := wsjson.Write(ctx, ws, frame{Type: "ready"}); err != nil {
		t.Fatal(err)
	}
	return ws
}

func TestLiveLossRequiresConfirmation(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	ledger, store := testLedger(t)
	h := NewHub(scheduler.New(scheduler.Config{}), ledger, store)
	detached := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeAgent(w, r, "general", []string{"echo"})
		detached <- struct{}{}
	}))
	defer server.Close()
	session := token()
	ws := connectPeer(t, ctx, server.URL, "builder", session)
	defer func() { ws.CloseNow() }()
	read := func(kind string) frame {
		t.Helper()
		var m frame
		if err := wsjson.Read(ctx, ws, &m); err != nil || m.Type != kind {
			t.Fatalf("want %s, got %+v: %v", kind, m, err)
		}
		return m
	}
	send := func(m frame) {
		t.Helper()
		if err := wsjson.Write(ctx, ws, m); err != nil {
			t.Fatal(err)
		}
	}
	for _, run := range []string{"lost", "malformed", "canceled", "reconnect", "expired"} {
		job, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			res, err := h.Offer(job, engine.Assignment{Run: run, Agent: "builder", Handler: "echo", Invocation: 7, Attempt: 1})
			if err == nil {
				_, err = res.Start(job, nil)
				res.Release()
			}
			done <- err
		}()
		id := read("offer").Token
		send(frame{Type: "accepted", Token: id})
		if read("start").Token != id {
			t.Fatal("started a different token")
		}
		switch run {
		case "malformed":
			send(frame{Type: "completed", Token: id, Outcome: &outcome{Lost: true}})
		case "reconnect", "expired":
			ws.CloseNow()
			select {
			case <-detached:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if run == "expired" {
				// Exercise the real lease-expiry callback without a 30s wait.
				h.mu.Lock()
				h.peers["builder"].disconnected.Reset(0)
				h.mu.Unlock()
				break
			}
			ws = connectPeer(t, ctx, server.URL, "builder", session)
			if read("probe").Token != id {
				t.Fatal("probed a different token")
			}
			// A receipt replayed from the spool precedes the probe response.
			send(frame{Type: "completed", Token: id, Outcome: &outcome{Output: json.RawMessage("42")}})
			send(frame{Type: "lost", Token: id})
		default:
			if run == "canceled" {
				cancel()
				read("cancel")
			}
			send(frame{Type: "lost", Token: id})
		}
		err := <-done
		cancel()
		if run == "reconnect" {
			if err != nil {
				t.Fatalf("replayed receipt: %v", err)
			}
		} else if !errors.Is(err, engine.ErrIndeterminate) || errors.Is(err, engine.ErrOutcomeLost) != (run == "lost" || run == "expired") {
			t.Fatalf("%s: %v", run, err)
		}
	}
}

func testLedger(t *testing.T) (*Ledger, engine.History) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "history.db")
	store, err := history.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	l, err := OpenLedger(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l, store
}

func TestRecoveryReceiptArrivalWinsOverReconcileOrder(t *testing.T) {
	ctx := t.Context()
	l, _ := testLedger(t)
	h := NewHub(nil, l, nil)
	var nodes []engine.Node
	var ids []string
	for i := 1; i <= 2; i++ {
		id := token()
		if err := l.authorize(ctx, id, token(), engine.Assignment{Run: "job", Agent: "builder", Invocation: engine.ID(i), Attempt: 1}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		nodes = append(nodes, engine.Node{Invocation: engine.Invocation{ID: engine.ID(i)}, Agent: "builder", Status: engine.Dispatched, Attempts: 1})
	}
	if err := h.Expect(ctx, "job", engine.Trace{Nodes: nodes}); err != nil {
		t.Fatal(err)
	}
	// Only the second attempt replied in time. Both deadlines have passed
	// before the owner can inspect the second receipt.
	h.missing[ids[1]].result <- outcome{Output: json.RawMessage("42")}
	if _, err := l.db.ExecContext(ctx, `UPDATE leases SET expires=0`); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		h.missing[id].expires = time.Now().Add(-time.Second)
	}
	if _, err := h.Reconcile(ctx, "job", nodes[0]); !errors.Is(err, engine.ErrOutcomeLost) {
		t.Fatalf("no receipt after lease: %v", err)
	}
	if got, err := h.Reconcile(ctx, "job", nodes[1]); err != nil || string(got.Output) != "42" {
		t.Fatalf("buffered receipt: %+v, %v", got, err)
	}
	if _, err := h.Reconcile(ctx, "job", nodes[1]); !errors.Is(err, engine.ErrIndeterminate) || errors.Is(err, engine.ErrOutcomeLost) {
		t.Fatalf("consumed token authorized twice: %v", err)
	}
}

func TestRejectedReceiptCannotAgeIntoLoss(t *testing.T) {
	ctx := t.Context()
	l, _ := testLedger(t)
	generation := token()
	n := engine.Node{Invocation: engine.Invocation{ID: 1}, Agent: "builder", Status: engine.Dispatched, Attempts: 1}
	trace := engine.Trace{Nodes: []engine.Node{n}}
	for run, receipt := range map[string]outcome{
		"malformed":  {},
		"unverified": {Output: json.RawMessage("42")},
		"conflict":   {Output: json.RawMessage("42"), Error: "handler failed"},
	} {
		h := NewHub(nil, l, nil)
		h.Verify = func(context.Context, string, json.RawMessage) error { return engine.ErrOutcomeLost }
		id := token()
		if err := l.authorize(ctx, id, generation, engine.Assignment{Run: run, Agent: n.Agent, Invocation: n.ID, Attempt: 1}); err != nil {
			t.Fatal(err)
		}
		if err := h.Expect(ctx, run, trace); err != nil {
			t.Fatal(err)
		}
		h.missing[id].result <- receipt
		if _, err := h.Reconcile(ctx, run, n); !errors.Is(err, engine.ErrIndeterminate) || errors.Is(err, engine.ErrOutcomeLost) {
			t.Fatalf("%s: %v", run, err)
		}
		if err := l.renew(ctx, generation); err != nil {
			t.Fatal(err)
		}
		if _, _, err := l.lookup(ctx, run, n); !errors.Is(err, engine.ErrIndeterminate) {
			t.Fatalf("generation renewal cleared refusal for %s: %v", run, err)
		}
		if _, err := l.db.ExecContext(ctx, `UPDATE leases SET expires=0 WHERE expires>=0`); err != nil {
			t.Fatal(err)
		}
		if _, err := l.db.ExecContext(ctx, `UPDATE renewals SET expires=0`); err != nil {
			t.Fatal(err)
		}
		restarted := NewHub(nil, l, nil)
		if err := restarted.Expect(ctx, run, trace); err != nil {
			t.Fatal(err)
		}
		if _, err := restarted.Reconcile(ctx, run, n); !errors.Is(err, engine.ErrIndeterminate) || errors.Is(err, engine.ErrOutcomeLost) {
			t.Fatalf("%s allowed repeat after restart: %v", run, err)
		}
	}
}

func TestRecoveryLossFences(t *testing.T) {
	ctx := t.Context()
	l, _ := testLedger(t)
	h := NewHub(nil, l, nil)
	n := engine.Node{Invocation: engine.Invocation{ID: 1}, Status: engine.Dispatched, Agent: "builder", Attempts: 1}
	id := token()
	if err := l.authorize(ctx, id, token(), engine.Assignment{Run: "job", Agent: n.Agent, Invocation: n.ID, Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	refused := func(ctx context.Context, why string, n engine.Node) {
		t.Helper()
		if _, err := h.Reconcile(ctx, "job", n); err == nil || errors.Is(err, engine.ErrOutcomeLost) {
			t.Fatalf("%s: %v", why, err)
		}
	}
	refused(ctx, "unexpired lease without startup binding", n)
	wrong := n
	wrong.Agent = "other"
	refused(ctx, "wrong agent", wrong)
	if _, err := l.db.ExecContext(ctx, `UPDATE leases SET expires=0`); err != nil {
		t.Fatal(err)
	}
	if err := h.Expect(ctx, "job", engine.Trace{Nodes: []engine.Node{n}}); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	refused(canceled, "canceled", n)
	deadline, stop := context.WithTimeout(ctx, 0)
	defer stop()
	refused(deadline, "deadline", n)
	h.peers[n.Agent] = &peer{draining: []string{id}}
	refused(ctx, "reconnecting owner still draining", n)
	l.Close()
	refused(ctx, "unavailable ledger", n)
}

type resultHistory struct {
	engine.History
	results []engine.Result
}

func (s resultHistory) Load(context.Context, string) ([]engine.Event, error) {
	return []engine.Event{{Kind: engine.Completed, Results: s.results}}, nil
}

func TestLateReceiptForInterruptedAttemptIsNotAcknowledged(t *testing.T) {
	ctx := t.Context()
	l, _ := testLedger(t)
	old, current := token(), token()
	for i, id := range []string{old, current} {
		if err := l.authorize(ctx, id, token(), engine.Assignment{Run: "job", Agent: "builder", Invocation: 1, Attempt: i + 1}); err != nil {
			t.Fatal(err)
		}
	}
	h := resultHistory{results: []engine.Result{
		{Invocation: 1, Attempt: 1, Failure: &engine.Failure{Kind: "interrupted"}, RetryAt: 123},
		{Invocation: 1, Attempt: 2, Output: json.RawMessage("42")},
	}}
	if l.acknowledged(ctx, "builder", old, h) || !l.acknowledged(ctx, "builder", current, h) || l.acknowledged(ctx, "other", current, h) {
		t.Fatal("ack did not require a recorded outcome for the exact owned token")
	}
}

func TestRetiredReceiptStillRequiresExactOwner(t *testing.T) {
	ctx := t.Context()
	l, h := testLedger(t)
	id := token()
	a := engine.Assignment{Run: "job", Agent: "builder", Invocation: 1, Attempt: 1}
	if err := l.authorize(ctx, id, token(), a); err != nil {
		t.Fatal(err)
	}
	for seq, event := range []engine.Event{
		{Kind: engine.Started, At: 1},
		{Kind: engine.Completed, At: 2, Results: []engine.Result{{Invocation: 1, Attempt: 1, Output: json.RawMessage("42")}}},
		{Kind: engine.Finished, At: 3},
	} {
		if err := h.Append(ctx, a.Run, seq, event); err != nil {
			t.Fatal(err)
		}
	}
	n, err := maintenance.PruneHistory(ctx, l.db, maintenance.Policy{Runs: time.Hour}, time.Now().Add(2*time.Hour), true)
	if err != nil || n.Runs != 1 {
		t.Fatal(n, err)
	}
	if !l.acknowledged(ctx, a.Agent, id, h) || l.acknowledged(ctx, "other", id, h) || l.acknowledged(ctx, a.Agent, token(), h) {
		t.Fatal("late ACK did not match the retired receipt")
	}
	if err := l.authorize(ctx, token(), token(), a); err == nil {
		t.Fatal("new lease for retired run")
	}
	a.Run = "other"
	if err := l.authorize(ctx, id, token(), a); err == nil {
		t.Fatal("reused a retired receipt token")
	}
}
