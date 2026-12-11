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
	"nebula/internal/resource"
	"nebula/internal/scheduler"
)

// Exercise the actual transport, including an outcome arriving after the
// coordinator restarts. A following control response serves as a barrier.
func TestReconnectOnlyAcceptsUnexpiredOwnedReceipt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "history.db")
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ledger, err := OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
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
	if _, err := hub.Reconcile(ctx, "expired", n); !errors.Is(err, engine.ErrIndeterminate) {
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
	connectPeer := func(id string) *websocket.Conn {
		t.Helper()
		ws, _, err := websocket.Dial(ctx, server.URL, &websocket.DialOptions{HTTPHeader: http.Header{"X-Nebula-Agent": []string{id}}})
		if err != nil {
			t.Fatal(err)
		}
		hello := frame{Type: "register", Version: protocol, Agent: &scheduler.Agent{ID: id, Handlers: []string{"echo"}}, Session: token()}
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
	usage := &resource.Usage{CPUSource: resource.Rusage, CPUUs: 1123}
	send := func(ws *websocket.Conn, id, output string) {
		t.Helper()
		if err := wsjson.Write(ctx, ws, frame{Type: "completed", Outcome: &outcome{Output: json.RawMessage(output), Usage: usage}, Token: id}); err != nil {
			t.Fatal(err)
		}
	}
	wrong := connectPeer("stranger")
	send(wrong, owner, "0")
	wrong.Close(websocket.StatusNormalClosure, "")
	right := connectPeer("builder")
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
	if _, err := hub.Reconcile(ctx, "active", n); !errors.Is(err, engine.ErrIndeterminate) {
		t.Fatalf("duplicate settled twice: %v", err)
	}
	got.Committed()
	var ack frame
	if err := wsjson.Read(ctx, right, &ack); err != nil || ack.Type != "ack" || ack.Token != owner {
		t.Fatalf("ack: %+v %v", ack, err)
	}
}
