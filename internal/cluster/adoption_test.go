package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

func waitAdoption(t *testing.T, ctx context.Context, condition func() bool) {
	t.Helper()
	for !condition() {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
}

// A real agent and two independent hub generations behind one authenticated
// endpoint. Hold execution across demotion and publish only to the new owner.
func TestLiveAdoption(t *testing.T) {
	for _, finish := range []string{"publish", "download", "cancel"} {
		t.Run(finish, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 6*time.Second)
			defer stop()
			l, history := testLedger(t)
			var leader atomic.Pointer[Hub]
			hub := func(epoch int64) *Hub {
				h := NewHub(scheduler.New(scheduler.Config{}), l, history)
				h.Epoch = epoch
				h.Authority = func() bool { return leader.Load() == h }
				return h
			}
			old, next := hub(1), hub(2)
			leader.Store(old)
			key := token()
			objects := archiveStore(t, t.TempDir())
			input, err := objects.Snapshot(ctx, t.TempDir(), []string{"."})
			if err != nil {
				t.Fatal(err)
			}
			command, err := json.Marshal(map[string]any{"input": input, "outputs": []string{"out"}})
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			worker := archiveStore(t, dir)
			src := t.TempDir()
			if err := os.WriteFile(filepath.Join(src, "out"), []byte("effect"), 0600); err != nil {
				t.Fatal(err)
			}
			ref, err := worker.Snapshot(ctx, src, []string{"out"})
			if err != nil {
				t.Fatal(err)
			}
			output, err := json.Marshal(ref)
			if err != nil {
				t.Fatal(err)
			}
			next.Verify = func(ctx context.Context, handler string, raw json.RawMessage) error {
				if handler != "exec" || string(raw) != string(output) {
					return errors.New("wrong adopted output")
				}
				return objects.Verify(ctx, ref)
			}
			download := make(chan struct{}, 1)
			mux := http.NewServeMux()
			mux.HandleFunc("/api/agent", func(w http.ResponseWriter, r *http.Request) {
				leader.Load().ServeAgent(w, r, "general", []string{"exec"})
			})
			mux.HandleFunc("/api/artifacts/{digest}", func(w http.ResponseWriter, r *http.Request) {
				if finish == "download" && r.Method == http.MethodGet && leader.Load() == old {
					// The agent must retry this exact GET against the new hub.
					select {
					case download <- struct{}{}:
					default:
					}
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				leader.Load().Archives(objects)(w, r)
			})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get(agentHeader) != "builder" {
					http.Error(w, "bad credential", http.StatusUnauthorized)
					return
				}
				mux.ServeHTTP(w, r)
			}))
			defer server.Close()
			started, complete := make(chan struct{}), make(chan struct{})
			var starts atomic.Int32
			options := scheduler.Options{
				Resources:   scheduler.Resources{CPUMillis: 1000},
				Concurrency: scheduler.Concurrency{Group: "release", Limit: 1},
			}
			a := &Agent{
				Server: server.URL, Key: key, Dir: dir, Store: worker, Logs: io.Discard,
				Info: scheduler.Agent{ID: "builder", Handlers: []string{"exec"}, Capacity: options.Resources},
				Steps: engine.Registry{"exec": func(ctx context.Context, _ json.RawMessage) (engine.Result, error) {
					if starts.Add(1) == 1 {
						close(started)
					}
					select {
					case <-ctx.Done():
						return engine.Result{}, ctx.Err()
					case <-complete:
						return engine.Result{Output: output}, nil
					}
				}},
			}
			done := make(chan error, 1)
			go func() { done <- a.Run(ctx) }()
			defer func() {
				stop()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			waitAdoption(t, ctx, func() bool { return old.Scheduler.Stats().Agents == 1 })
			n := engine.Node{Invocation: engine.Invocation{ID: 1, Name: "build", Handler: "exec"}, Agent: "builder", Status: engine.Dispatched, Attempts: 1, Options: &options}
			assignment := engine.Assignment{
				Run: "job", Agent: n.Agent, Invocation: n.ID, Attempt: 1, Handler: n.Handler,
				Input: command, Options: options,
			}
			res, err := old.Offer(ctx, assignment)
			if err != nil {
				t.Fatal(err)
			}
			oldJob, cancelOld := context.WithCancel(ctx)
			defer cancelOld()
			fenced := make(chan error, 1)
			go func() {
				_, err := res.Start(oldJob, nil)
				res.Release()
				fenced <- err
			}()
			cut := started
			if finish == "download" {
				cut = download
			}
			select {
			case <-cut:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			id, _, err := l.lookup(ctx, "job", n)
			if err != nil || id == "" {
				t.Fatal("missing authorization", err)
			}
			if err := next.Expect(ctx, "job", engine.Trace{Nodes: []engine.Node{n}}); err != nil {
				t.Fatal(err)
			}
			old.mu.Lock()
			conn := old.peers[n.Agent].conn
			old.mu.Unlock()
			leader.Store(next)
			cancelOld()
			if err := <-fenced; !errors.Is(err, engine.ErrIndeterminate) || errors.Is(err, engine.ErrOutcomeLost) {
				t.Fatalf("demotion classified as lost: %v", err)
			}
			if conn.send(frame{Type: "cancel", Token: id}) {
				t.Fatal("fenced owner sent cancellation")
			}
			waitAdoption(t, ctx, func() bool { return next.Scheduler.Stats().Agents == 1 })
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("adopted download failed", ctx.Err())
			}
			if err := worker.Verify(ctx, input); err != nil {
				t.Fatal("assigned input unavailable", err)
			}
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set(agentHeader, n.Agent)
			req.Header.Set(attemptHeader, id)
			req.SetPathValue("digest", ref.Digest)
			w := httptest.NewRecorder()
			next.Archives(objects)(w, req)
			if w.Code != http.StatusForbidden {
				t.Fatalf("adoption permitted an unassigned digest: %d", w.Code)
			}
			if !next.PermitOwners()["job"] || next.Scheduler.Stats().DrainingAgents != 1 {
				t.Fatal("lost permit or advertised occupied capacity")
			}
			if err := next.FleetAction(ctx, "undrain", []string{n.Agent}); err != nil || next.Scheduler.Stats().DrainingAgents != 1 {
				t.Fatal("operator resume overrode adoption drain", err)
			}
			next.mu.Lock()
			p := next.peers[n.Agent]
			initial := next.missing[id].expires
			next.mu.Unlock()
			if err := next.renew(ctx, p); err != nil {
				t.Fatal(err)
			}
			if got, expires, err := l.lookup(ctx, "job", n); err != nil || got != id || !expires.After(initial) {
				t.Fatal("adopted heartbeat did not renew the original lease", err)
			}
			job, cancel := context.WithCancel(ctx)
			defer cancel()
			type result struct {
				r   engine.Receipt
				err error
			}
			reconciled := make(chan result, 1)
			go func() {
				r, err := next.Reconcile(job, "job", n)
				reconciled <- result{r, err}
			}()
			waitAdoption(t, ctx, func() bool {
				next.mu.Lock()
				defer next.mu.Unlock()
				return next.missing[id] != nil && next.missing[id].claimed
			})
			if finish == "cancel" {
				cancel()
			} else {
				close(complete)
			}
			got := <-reconciled
			if got.err != nil || starts.Load() != 1 || got.r.Committed == nil {
				t.Fatalf("attempt count %d, receipt error %v", starts.Load(), got.err)
			}
			if finish == "cancel" && !errors.Is(got.r.Failure, context.Canceled) ||
				finish != "cancel" && (got.r.Failure != nil || string(got.r.Output) != string(output)) {
				t.Fatalf("unexpected receipt: %+v", got.r)
			}
			if next.Recovering() != 0 || next.Scheduler.Stats().DrainingAgents != 0 || len(next.PermitOwners()) != 0 {
				t.Fatal("adopted attempt retained capacity or permit")
			}
			if _, err := os.Stat(a.path(id)); err != nil {
				t.Fatal("receipt removed before commit", err)
			}
			got.r.Committed()
			waitAdoption(t, ctx, func() bool {
				_, err := os.Stat(a.path(id))
				return os.IsNotExist(err)
			})
		})
	}
}

func TestAdoptionRequiresExactDurableAuthorization(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	l, history := testLedger(t)
	h := NewHub(scheduler.New(scheduler.Config{}), l, history)
	h.Epoch, h.Authority = 9, func() bool { return true }
	generation := token()
	known := make(map[string]string)
	n := engine.Node{Invocation: engine.Invocation{ID: 1, Name: "exec"}, Status: engine.Dispatched, Agent: "builder", Attempts: 1}
	for _, run := range []string{"active", "absent", "expired", "invalidated", "workspace", "unbound"} {
		id := token()
		known[run] = id
		if err := l.authorize(ctx, id, generation, engine.Assignment{Run: run, Agent: n.Agent, Invocation: n.ID, Attempt: 1}); err != nil {
			t.Fatal(err)
		}
		if run == "unbound" {
			continue
		}
		node := n
		if run == "workspace" {
			node.Handler = "workspace.exec"
		}
		if err := h.Expect(ctx, run, engine.Trace{Nodes: []engine.Node{node}}); err != nil {
			t.Fatal(err)
		}
	}
	// Invalidate after Expect to exercise the durable compare-and-transfer.
	if err := l.invalidate(ctx, known["invalidated"]); err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.ExecContext(ctx, `UPDATE leases SET expires=0 WHERE token=?`, known["expired"]); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeAgent(w, r, "general", []string{"exec", "workspace.exec"})
	}))
	defer server.Close()
	active := known["active"]
	register := func(agent string, want []string) *websocket.Conn {
		t.Helper()
		ws, _, err := websocket.Dial(ctx, server.URL, &websocket.DialOptions{HTTPHeader: http.Header{agentHeader: []string{agent}}})
		if err != nil {
			t.Fatal(err)
		}
		hello := frame{
			Type: "register", Version: protocol, Epoch: 8, Session: token(), Agent: &scheduler.Agent{ID: agent, Handlers: []string{"exec", "workspace.exec"}},
			Tokens: []string{active, known["expired"], known["invalidated"], known["workspace"], known["unbound"], token()},
			Input:  json.RawMessage(`{"outputs":["forged"]}`),
		}
		if err := wsjson.Write(ctx, ws, hello); err != nil {
			t.Fatal(err)
		}
		var welcome frame
		if err := wsjson.Read(ctx, ws, &welcome); err != nil || welcome.Epoch != 9 || welcome.Resume || !slices.Equal(welcome.Tokens, want) {
			t.Fatalf("incorrect adoption for %s: %v", agent, err)
		}
		if err := wsjson.Write(ctx, ws, frame{Type: "ready", Epoch: 9}); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	wrong := register("stranger", nil)
	defer wrong.CloseNow()
	right := register(n.Agent, []string{active})
	defer right.CloseNow()
	waitAdoption(t, ctx, func() bool { return h.Scheduler.Stats().Agents == 2 })
	h.mu.Lock()
	p := h.peers[n.Agent]
	forged := p.pending[active].archives.upload
	h.mu.Unlock()
	if forged {
		t.Fatal("registration forged an upload grant")
	}
	_, initial, err := l.lookup(ctx, "absent", n)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.renew(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, expires, err := l.lookup(ctx, "absent", n); err != nil || !expires.Equal(initial) {
		t.Fatal("heartbeat revived an absent sibling", err)
	}
	if err := wsjson.Write(ctx, right, frame{Type: "completed", Token: active, Outcome: &outcome{Lost: true}}); err != nil {
		t.Fatal(err)
	}
	if r, err := h.Reconcile(ctx, "active", n); !errors.Is(err, engine.ErrIndeterminate) || errors.Is(err, engine.ErrOutcomeLost) || r.Committed != nil {
		t.Fatal("malformed receipt treated as loss or acknowledged", err)
	}
	if _, _, err := l.lookup(ctx, "active", n); !errors.Is(err, engine.ErrIndeterminate) {
		t.Fatal("invalid receipt did not fence the authorization", err)
	}
}

// Even after restarting the agent, an old coordinator may neither resume the
// session nor retire a receipt. A stale frame on a newer socket is fatal too.
func TestAgentEpochFence(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	id := token()
	receipts := filepath.Join(dir, "receipts")
	if err := os.MkdirAll(receipts, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(frame{Type: "completed", Token: id, Outcome: &outcome{Output: json.RawMessage("42")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := spool(filepath.Join(receipts, id), data); err != nil {
		t.Fatal(err)
	}
	for _, epoch := range []int64{7, 6, 0} {
		run, stop := context.WithCancel(ctx)
		result := make(chan error, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ws, err := websocket.Accept(w, r, nil)
			if err != nil {
				result <- err
				return
			}
			defer ws.CloseNow()
			check := func() error {
				var hello frame
				if err := wsjson.Read(run, ws, &hello); err != nil {
					return err
				}
				if hello.Type != "register" || epoch != 7 && hello.Epoch != 7 {
					return errors.New("agent forgot its epoch")
				}
				if err := wsjson.Write(run, ws, frame{Type: "welcome", Version: protocol, Epoch: epoch}); err != nil {
					return err
				}
				if epoch == 7 {
					for _, want := range []string{"ready", "completed"} {
						var got frame
						if err := wsjson.Read(run, ws, &got); err != nil {
							return err
						}
						if got.Type != want {
							return errors.New("missing ready or receipt")
						}
					}
					if err := wsjson.Write(run, ws, frame{Type: "ack", Token: id, Epoch: 6}); err != nil {
						return err
					}
				}
				// Rejection must terminate the WebSocket before any more work.
				if _, _, err := ws.Read(run); err == nil || run.Err() != nil {
					return errors.New("accepted obsolete coordinator")
				}
				return nil
			}
			result <- check()
		}))
		a := &Agent{Dir: dir, Server: server.URL, Logs: io.Discard, Info: scheduler.Agent{ID: "builder"}}
		done := make(chan error, 1)
		go func() { done <- a.Run(run) }()
		select {
		case err = <-result:
		case <-ctx.Done():
			err = ctx.Err()
		}
		stop()
		server.Close()
		if e := <-done; err != nil || e != nil {
			t.Fatalf("epoch %d: server=%v agent=%v", epoch, err, e)
		}
		if _, err := os.Stat(a.path(id)); err != nil {
			t.Fatal("obsolete ACK retired the receipt", err)
		}
	}
}

// Advance the actual reconciliation timer through two durable renewals and
// then a complete outage. The initial authorization must not age into a
// repeat while the adopted agent still owns the effect.
func TestAdoptedReceiptDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		l, history := testLedger(t)
		h := NewHub(scheduler.New(scheduler.Config{}), l, history)
		h.Epoch, h.Authority = 2, func() bool { return true }
		opts := scheduler.Options{Concurrency: scheduler.Concurrency{Group: "deploy", Limit: 1}}
		n := engine.Node{Invocation: engine.Invocation{ID: 1, Name: "echo"}, Status: engine.Dispatched, Agent: "builder", Attempts: 1, Options: &opts}
		id := token()
		if err := l.authorize(ctx, id, token(), engine.Assignment{Run: "job", Agent: n.Agent, Invocation: n.ID, Attempt: 1}); err != nil {
			t.Fatal(err)
		}
		if err := h.Expect(ctx, "job", engine.Trace{Nodes: []engine.Node{n}}); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := h.Reconcile(ctx, "job", n)
			done <- err
		}()
		synctest.Wait()
		p := &peer{id: n.Agent, conn: &link{}, generation: token(), grants: map[string]string{"echo": ""}, pending: map[string]*offer{}, expired: make(chan struct{})}
		h.peers[n.Agent] = p
		time.Sleep(lease / 2)
		if ids, err := h.adopt(ctx, p, []string{id}); err != nil || !slices.Equal(ids, []string{id}) {
			t.Fatal("could not adopt live attempt", err)
		}
		for range 2 {
			time.Sleep(lease - heartbeat)
			if err := h.renew(ctx, p); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if len(done) != 0 || !h.PermitOwners()["job"] {
				t.Fatal("original deadline stole a live authorization")
			}
		}
		h.detach(p, p.conn)
		time.Sleep(lease + time.Second)
		synctest.Wait()
		if err := <-done; !errors.Is(err, engine.ErrOutcomeLost) || len(h.PermitOwners()) != 0 {
			t.Fatal("expired silent owner retained its reservation", err)
		}
	})
}
