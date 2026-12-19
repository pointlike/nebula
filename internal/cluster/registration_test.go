package cluster

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

// An already upgraded connection may still be sending its hello when a
// credential is disabled, an identity enrolled, or its pool reassigned.
func TestRegistrationFencesStaleHandshake(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	l, history := testLedger(t)
	h := NewHub(scheduler.New(scheduler.Config{}), l, history)
	h.Authenticate = func(id, key string) (string, bool) { return "new", id == "builder" && key == "key" }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeAgent(w, r, "old", []string{"echo"})
	}))
	defer server.Close()
	headers := http.Header{agentHeader: []string{"builder"}, "Authorization": []string{"Bearer key"}}
	ws, _, err := websocket.Dial(ctx, server.URL, &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	hello := frame{Type: "register", Session: token(), Version: 5, Agent: &scheduler.Agent{ID: "builder", Handlers: []string{"echo"}}}
	if err := wsjson.Write(ctx, ws, hello); err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Read(ctx, ws, new(frame)); err == nil || ctx.Err() != nil {
		t.Fatal("expected stale pool to close before welcome")
	}
}

func TestRegistrationMoveBlockers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	l, history := testLedger(t)
	s := scheduler.New(scheduler.Config{})
	h := NewHub(s, l, history)
	const id = "builder"
	blocked := func(action string) {
		t.Helper()
		finish, err := h.LockRegistration(id, action)
		if finish != nil {
			finish(false)
		}
		if !errors.Is(err, ErrAgentBusy) {
			t.Fatalf("unsafe %s: %v", action, err)
		}
	}
	// A successor can have a durable receipt assignment but no fleet
	// record, live socket or active lease in the new scheduler.
	n := engine.Node{Invocation: engine.Invocation{ID: 1, Name: "echo"}, Agent: id, Status: engine.Dispatched, Attempts: 1}
	if err := l.authorize(ctx, token(), token(), engine.Assignment{Run: "job", Agent: id, Invocation: n.ID, Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	if err := h.Expect(ctx, "job", engine.Trace{Nodes: []engine.Node{n}}); err != nil {
		t.Fatal(err)
	}
	blocked("move")
	blocked("enroll")
	h.EndRecovery("job")

	hello := frame{Type: "register", Session: token(), Version: 5, Agent: &scheduler.Agent{ID: id, Handlers: []string{"echo"}}}
	_, _, disconnect := enroll(t, ctx, h, hello, nil)
	if err := s.Begin("run", scheduler.Policy{}); err != nil {
		t.Fatal(err)
	}
	defer s.End("run")
	session, err := s.Open(ctx, "run", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if err := session.Submit([]scheduler.Request{{Invocation: 1, Handler: "echo"}}); err != nil {
		t.Fatal(err)
	}
	leases, err := session.Take()
	if err != nil || len(leases) != 1 {
		t.Fatalf("reservation: %v", err)
	}
	fleetChange(t, h, "drain", id)
	blocked("move")
	blocked("revoke")
	pin := leases[0].Pin()
	leases[0].Release()
	disconnect()
	blocked("move")
	pin.Release()
	blocked("enroll") // a shared-key generation is still resumable
	finish, err := h.LockRegistration(id, "move")
	if err != nil {
		t.Fatal(err)
	}
	finish(true)
	if len(s.Agents()) != 0 {
		t.Fatal("stale registration retained after move")
	}
}
