package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/fleet"
	"nebula/internal/local"
	"nebula/internal/scheduler"
)

func TestRemoteWorkspaceAttemptTimeout(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("requires sleep")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	l, history := testLedger(t)
	h := NewHub(scheduler.New(scheduler.Config{}), l, history)
	handlers := []string{"workspace.exec"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeAgent(w, r, "general", handlers)
	}))
	defer server.Close()
	dir := t.TempDir()
	runner := local.Runner{TempDir: dir, Store: archiveStore(t, dir)}
	input, err := runner.Store.Snapshot(ctx, t.TempDir(), []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	capacity := scheduler.Resources{CPUMillis: 1000}
	a := Agent{Server: server.URL, Dir: dir, Logs: io.Discard, Store: runner.Store, Workspace: runner.Workspace,
		Info: scheduler.Agent{ID: "builder", Handlers: handlers, Capacity: capacity, MaxConcurrent: 1}}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	waitAdoption(t, ctx, func() bool { return h.Scheduler.Stats().Agents == 1 })
	// The coordinator's own context stays live: only the agent can stop
	// this process and record the timeout for a future receipt replay.
	for i, duration := range []string{"15", "0"} {
		raw, err := json.Marshal(local.Command{Input: &input, Argv: []string{"sleep", duration}})
		if err != nil {
			t.Fatal(err)
		}
		opts := scheduler.Options{Resources: capacity}
		if i == 0 {
			opts.TimeoutMs = 200
		}
		res, err := h.Offer(ctx, engine.Assignment{
			Run: "job", Agent: "builder", Scope: 1, Invocation: engine.ID(i + 2),
			Attempt: 1, Handler: handlers[0], Input: raw, Options: opts,
		})
		if err != nil {
			t.Fatal(err)
		}
		r, err := res.Start(ctx, nil)
		res.Release()
		if i == 0 && !errors.Is(err, engine.ErrAttemptTimeout) || i == 1 && err != nil || r.Usage == nil || r.Usage.ProcessUs == 0 {
			t.Fatalf("command %d: %+v, %v", i, r, err)
		}
		res.Committed()
	}
	if err := h.CloseScope("builder", "job", 1); err != nil {
		t.Fatal(err)
	}
	// Close follows both ACKs on the same ordered control stream.
	if receipts, err := a.receiptFiles(); err != nil || len(receipts) != 0 {
		t.Fatalf("receipts after commit: %v, %v", receipts, err)
	}
}

func TestAdoptedAttemptTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		l, history := testLedger(t)
		h := NewHub(scheduler.New(scheduler.Config{}), l, history)
		h.Epoch, h.Authority = 2, func() bool { return true }
		opts := &scheduler.Options{TimeoutMs: 10000, Concurrency: scheduler.Concurrency{Group: "deploy", Limit: 1}}
		n := engine.Node{
			Invocation: engine.Invocation{ID: 1, Name: "echo"}, Status: engine.Dispatched,
			Agent: "builder", Attempts: 1, Options: opts, AuthorizedAt: time.Now().UnixMicro(),
		}
		id := token()
		if err := l.authorize(ctx, id, token(), engine.Assignment{Run: "job", Agent: n.Agent, Invocation: n.ID, Attempt: 1}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(6 * time.Second)
		if err := h.Expect(ctx, "job", engine.Trace{Nodes: []engine.Node{n}}); err != nil {
			t.Fatal(err)
		}
		conn := &link{ctx: ctx, control: make(chan frame, 1)}
		p := &peer{id: n.Agent, generation: token(), ready: true, conn: conn, grants: map[string]string{"echo": ""}, pending: map[string]*offer{}}
		h.peers[p.id], h.records[p.id] = p, &fleet.Agent{}
		if ids, err := h.adopt(ctx, p, []string{id}); err != nil || len(ids) != 1 {
			t.Fatal("adoption failed", err)
		}
		// No replay waiter yet. The adoption must enforce the original
		// deadline itself, and hold the permit through confirmation.
		time.Sleep(4 * time.Second)
		synctest.Wait()
		select {
		case m := <-conn.control:
			if m.Type != "cancel" || !m.TimedOut || m.Token != id || !h.PermitOwners()["job"] {
				t.Fatalf("incorrect cancellation: %+v", m)
			}
		default:
			t.Fatal("adoption restarted the attempt budget")
		}
		h.mu.Lock()
		h.receiveMissing(p, frame{Type: "completed", Token: id, Outcome: &outcome{Error: context.Canceled.Error(), Canceled: true}}, p.pending[id])
		h.mu.Unlock()
		r, err := h.Reconcile(ctx, "job", n)
		if err != nil || !errors.Is(r.Failure, context.DeadlineExceeded) || len(h.PermitOwners()) != 0 || p.adopted != 0 {
			t.Fatalf("receipt %+v err=%v", r, err)
		}
	})
}
