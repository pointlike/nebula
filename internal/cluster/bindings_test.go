package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"nebula/internal/binding"
	"nebula/internal/engine"
	"nebula/internal/extension"
	"nebula/internal/local"
	"nebula/internal/release"
	"nebula/internal/scheduler"
	"nebula/internal/secrets"
)

func testBindings() bindingList {
	return bindingList{
		{Name: "auth", Digest: strings.Repeat("a", 64)},
		{Name: "db", Type: "sql/v1", Digest: strings.Repeat("b", 64)},
	}
}

func boundOptions() scheduler.Options {
	return scheduler.Options{Resources: scheduler.Resources{CPUMillis: 1000}, Bindings: []binding.Request{
		{Env: "DATABASE", Name: "db", Type: "sql/v1"},
		{Env: "KEY", Name: "auth"},
		{Env: "SECOND_KEY", Name: "auth"},
	}}
}

func TestBindingRegistrationAndAdoption(t *testing.T) {
	build := release.Current()
	caps := testBindings()
	rotated, wrongType, extra := caps[1], caps[1], caps[1]
	rotated.Digest, wrongType.Type, extra.Name = strings.Repeat("c", 64), "sql/v2", "extra"
	for _, tc := range []struct {
		name             string
		build            *release.Manifest
		advertised, want bindingList
	}{
		{"remote-only", &build, append(testBindings(), extra), caps},
		{"changed-pin", &build, bindingList{caps[0], rotated}, caps[:1]},
		{"wrong-type", &build, bindingList{caps[0], wrongType}, caps[:1]},
		{"old-v6", &build, nil, nil},
		{"legacy", nil, caps, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			l, history := testLedger(t)
			h := NewHub(scheduler.New(scheduler.Config{}), l, history)
			h.Bindings, h.Epoch, h.Authority = caps, 2, func() bool { return true }
			id := token()
			a := engine.Assignment{Run: "job", Agent: "builder", Handler: "exec", Invocation: 1, Attempt: 1, Options: boundOptions()}
			n := engine.Node{Invocation: engine.Invocation{ID: 1, Name: "exec"}, Agent: a.Agent, Status: engine.Dispatched, Attempts: 1, Options: &a.Options}
			if err := l.authorize(ctx, id, token(), a); err != nil {
				t.Fatal(err)
			}
			if err := h.Expect(ctx, a.Run, engine.Trace{Nodes: []engine.Node{n}}); err != nil {
				t.Fatal(err)
			}
			hello := frame{Type: "register", Version: protocol, Build: tc.build, Session: token(), Tokens: []string{id},
				Agent: &scheduler.Agent{ID: a.Agent, Handlers: []string{a.Handler}, Bindings: tc.advertised}}
			ws, welcome, disconnect := enroll(t, ctx, h, hello, &agentHealth{Ready: true}, a.Handler)
			defer disconnect()
			got, live := inventory(t, h)[0], h.Scheduler.Agents()[0]
			match := slices.Equal(caps, tc.want)
			if !slices.Equal(got.Bindings, tc.want) || !slices.Equal(live.Bindings, tc.want) || !slices.Equal(welcome.BindingPins, tc.want) ||
				live.Fits("exec", a.Options) != match || !live.Fits("exec", scheduler.Options{}) || slices.Contains(welcome.Tokens, id) != match {
				t.Fatalf("incorrect effective grants or adoption: %+v %+v", got, welcome)
			}
			if len(got.Bindings) != 0 {
				got.Bindings[0].Digest = rotated.Digest
				if got.Fingerprint == fingerprint(got.Agent) || !slices.Equal(inventory(t, h)[0].Bindings, tc.want) {
					t.Fatal("snapshot mutable or fingerprint ignored effective pins")
				}
			}
			// A spooled receipt still settles the original attempt even when
			// the peer can no longer run it. A changed replay may not claim it.
			bad := n
			bad.Options = nil
			if _, err := h.Reconcile(ctx, a.Run, bad); !errors.Is(err, engine.ErrIndeterminate) {
				t.Fatal("accepted replay without original requests", err)
			}
			receipt := outcome{Error: "snapshot failed", InvalidResult: true, CacheBypass: "disabled"}
			if err := wsjson.Write(ctx, ws, frame{Type: "completed", Token: id, Outcome: &receipt}); err != nil {
				t.Fatal(err)
			}
			r, err := h.Reconcile(ctx, a.Run, n)
			if err != nil || !engine.IsInvalidResult(r.Failure) || r.Committed == nil ||
				r.Cache == nil || r.Cache.Status != "bypass" || r.Cache.Reason != "disabled" {
				t.Fatalf("recovered %+v: %v", r, err)
			}
			r.Committed()
			var ack frame
			if err := wsjson.Read(ctx, ws, &ack); err != nil || ack.Type != "ack" || ack.Token != id {
				t.Fatal("missing commit ACK", err)
			}
			if !match {
				if _, err := h.Offer(ctx, a); !errors.Is(err, engine.ErrOfferLost) {
					t.Fatal("offered without an exact grant", err)
				}
			}
		})
	}
}

func TestBindingLostWelcome(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	l, history := testLedger(t)
	h := NewHub(scheduler.New(scheduler.Config{}), l, history)
	h.Bindings, h.Epoch, h.Authority = testBindings(), 2, func() bool { return true }
	id, session := token(), token()
	options := boundOptions()
	n := engine.Node{Invocation: engine.Invocation{ID: 1, Name: "exec"}, Agent: "builder", Status: engine.Dispatched, Attempts: 1, Options: &options}
	if err := l.authorize(ctx, id, token(), engine.Assignment{Agent: n.Agent, Run: "job", Invocation: 1, Attempt: 1, Handler: n.Name, Options: options}); err != nil {
		t.Fatal(err)
	}
	if err := h.Expect(ctx, "job", engine.Trace{Nodes: []engine.Node{n}}); err != nil {
		t.Fatal(err)
	}
	defer h.EndRecovery("job")
	build := release.Current()
	hello := frame{Type: "register", Version: protocol, Build: &build, Session: session, Tokens: []string{id},
		Agent: &scheduler.Agent{ID: n.Agent, Handlers: []string{"exec"}, Bindings: testBindings()}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeAgent(w, r, "general", hello.Agent.Handlers)
	}))
	defer server.Close()
	register := func(raw []byte, wantWelcome bool) {
		t.Helper()
		ws, _, err := websocket.Dial(ctx, server.URL, &websocket.DialOptions{HTTPHeader: http.Header{agentHeader: []string{n.Agent}}})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		if err := ws.Write(ctx, websocket.MessageText, raw); err != nil {
			t.Fatal(err)
		}
		var reply frame
		err = wsjson.Read(ctx, ws, &reply)
		if !wantWelcome {
			if err == nil || ctx.Err() != nil {
				t.Fatal("welcomed invalid registration", err)
			}
			return
		}
		if err != nil || reply.Resume || !slices.Equal(reply.Tokens, hello.Tokens) || !slices.Equal(reply.BindingPins, h.Bindings) {
			t.Fatalf("unexpected adoption welcome: %+v %v", reply, err)
		}
	}
	raw, err := json.Marshal(hello)
	if err != nil {
		t.Fatal(err)
	}
	// Malformed advertisements must fail before filtering or adopting.
	for _, extra := range []string{`"value":"private"`, `"selector":{}`, `"config":{}`, `"argv":[]`, `"lease":"private"`} {
		register([]byte(strings.Replace(string(raw), `"name":"auth"`, `"name":"auth",`+extra, 1)), false)
	}
	register([]byte(strings.Replace(string(raw), `"name":"db"`, `"name":"auth"`, 1)), false)
	register([]byte(strings.Replace(string(raw), h.Bindings[0].Digest, "invalid", 1)), false)
	register(raw, true) // lose the socket before ready
	waitAdoption(t, ctx, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.peers[n.Agent].conn == nil
	})
	register([]byte(strings.Replace(string(raw), h.Bindings[0].Digest, strings.Repeat("c", 64), 1)), false)
	// A new, ungranted descriptor does not change the effective identity.
	hello.Agent.Bindings = append(hello.Agent.Bindings, binding.Capability{Name: "unused", Digest: h.Bindings[0].Digest})
	_, reply, disconnect := enroll(t, ctx, h, hello, &agentHealth{Ready: true}, "exec")
	defer disconnect()
	if reply.Resume || !slices.Equal(reply.Tokens, hello.Tokens) || !slices.Equal(reply.BindingPins, h.Bindings) {
		t.Fatalf("lost adoption after reconnect: %+v", reply)
	}
}

func TestAgentBindingPins(t *testing.T) {
	caps, d, opt := testBindings(), testExtension(), boundOptions()
	a := Agent{Info: scheduler.Agent{ID: "builder", Handlers: []string{"exec", "echo", "demo.echo"}, Bindings: caps, Capacity: opt.Resources},
		Extensions: extensionList{d}, Steps: engine.Registry{"exec": unexpectedStart, "echo": unexpectedStart, "demo.echo": unexpectedStart}}
	m := frame{Type: "offer", Run: "job", Invocation: 1, Handler: "exec", Options: &opt, BindingPins: caps}
	if !a.accept(m) {
		t.Fatal("valid pinned exec refused")
	}
	for _, mutate := range []func(*frame){
		func(f *frame) { f.BindingPins = nil },
		func(f *frame) { f.BindingPins = f.BindingPins[:1] },
		func(f *frame) { f.BindingPins[0].Digest = caps[1].Digest },
		func(f *frame) { f.Options.Bindings = nil },
		func(f *frame) { f.Options.Bindings = f.Options.Bindings[1:] },
		func(f *frame) { f.Options.Bindings[0].Type = "" },
		func(f *frame) { f.Options.Bindings[0].Env = "KEY" },
		func(f *frame) { f.Handler = "echo" },
		func(f *frame) { f.Handler = "demo.echo" },
		func(f *frame) { f.Scope = 1 },
		func(f *frame) { f.Run = "" },
		func(f *frame) { f.Input = json.RawMessage("null") },
	} {
		bad, options := m, opt.Clone()
		bad.BindingPins, bad.Options = slices.Clone(caps), &options
		mutate(&bad)
		if a.accept(bad) {
			t.Fatalf("accepted malformed binding offer: %+v", bad)
		}
	}
	m.Handler, m.ExtensionDigest = "demo.echo", d.Digest
	if !a.accept(m) {
		t.Fatal("valid pinned extension refused")
	}
	id := token()
	a.jobs = map[string]*task{id: {offer: m, done: make(chan struct{})}}
	for _, w := range []frame{
		{Version: 5, Resume: true},
		{Version: 6, Resume: true},
		{Version: 6, Tokens: []string{id}, BindingPins: caps[:1]},
		{Version: 5, Tokens: []string{id}, BindingPins: caps},
	} {
		if a.compatibleBindings(w) {
			t.Fatal("incompatible coordinator kept live work")
		}
	}
	if !a.compatibleBindings(frame{Version: 6, Tokens: []string{id}, BindingPins: caps}) || !a.compatibleBindings(frame{Version: 6}) {
		t.Fatal("compatible adoption or explicit non-adoption refused")
	}
}

// Neither the worker nor the coordinator has the value at offer time.
// The worker reads it only after the durable start, for either handler.
func TestRemoteBindingStart(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("requires sh")
	}
	dir := t.TempDir()
	const manifest = `{"name":"demo","version":"1.0","protocol":1,"handlers":{
		"demo.echo":{"command":["sh","-c","read -r request; test -s \"$KEY\" && echo 42"]}}}`
	if err := os.WriteFile(filepath.Join(dir, "extension.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	b, err := extension.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "bindings.json")
	const plan = `{"secrets":{"auth":{"env":"PRIVATE_TEST_SOURCE"},"unused":{"env":"OTHER_SOURCE"}}}`
	if err := os.WriteFile(config, []byte(plan), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := secrets.Load(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	l, history := testLedger(t)
	h := NewHub(scheduler.New(scheduler.Config{}), l, history)
	h.Bindings, h.Extensions = store.Capabilities(), extensionList{b.Descriptor()}
	handlers := []string{"exec", "demo.echo"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeAgent(w, r, "general", handlers)
	}))
	defer server.Close()
	opt := boundOptions()
	opt.Bindings = opt.Bindings[1:]
	runner := local.Runner{Store: archiveStore(t, t.TempDir()), TempDir: t.TempDir(), Bindings: store}
	a := Agent{Server: server.URL, Dir: t.TempDir(), Logs: io.Discard, Extensions: h.Extensions,
		Info:  scheduler.Agent{ID: "builder", Handlers: handlers, Bindings: store.Capabilities(), Capacity: opt.Resources},
		Steps: engine.Registry{"exec": runner.Handler("", false), "demo.echo": runner.Extension(b, "demo.echo")}}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	waitAdoption(t, ctx, func() bool { return h.Scheduler.Stats().Agents == 1 })
	for i, handler := range handlers {
		t.Setenv("PRIVATE_TEST_SOURCE", "")
		input := json.RawMessage(`42`)
		if handler == "exec" {
			// A successful exit followed by a failed output snapshot.
			input = json.RawMessage(`{"argv":["sh","-c","test -s \"$KEY\""],"outputs":["missing"],"cache":{}}`)
		}
		res, err := h.Offer(ctx, engine.Assignment{Agent: "builder", Run: "job", Invocation: engine.ID(i + 1), Attempt: 1, Handler: handler, Options: opt, Input: input})
		if err != nil {
			t.Fatal(err)
		}
		var offer frame
		a.mu.Lock()
		for _, j := range a.jobs {
			if j.cancel == nil {
				offer = j.offer
			}
		}
		a.mu.Unlock()
		if offer.Handler != handler || len(offer.Input) != 0 || !slices.Equal(offer.BindingPins, h.Bindings[:1]) ||
			handler == "demo.echo" && offer.ExtensionDigest != b.Descriptor().Digest {
			t.Fatalf("incorrect pre-start metadata: %+v", offer)
		}
		t.Setenv("PRIVATE_TEST_SOURCE", "only-on-worker")
		r, err := res.Start(ctx, nil)
		res.Release()
		if handler == "exec" {
			if !engine.IsInvalidResult(err) || r.Cache == nil || r.Cache.Reason != "disabled" {
				t.Fatalf("expected definitive snapshot failure with cache bypass: %+v %v", r, err)
			}
		} else if err != nil || string(r.Output) != "42" {
			t.Fatalf("bound extension: %+v %v", r, err)
		}
		data, err := os.ReadFile(a.path(offer.Token))
		if err != nil || strings.Contains(string(data), "only-on-worker") || strings.Contains(string(data), "PRIVATE_TEST_SOURCE") {
			t.Fatal("missing or unsafe receipt before commit", err)
		}
		res.Committed()
		waitAdoption(t, ctx, func() bool {
			_, err := os.Stat(a.path(offer.Token))
			return os.IsNotExist(err)
		})
	}
}

// Drop the accepting connection after effects but before the receipt.
// Retry and repeat are both enabled; neither may rerun this attempt.
func TestBoundExecFaultReconnect(t *testing.T) {
	for _, kind := range []string{"invalid-result", "indeterminate"} {
		t.Run(kind, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 6*time.Second)
			defer stop()
			l, history := testLedger(t)
			h := NewHub(scheduler.New(scheduler.Config{}), l, history)
			h.Bindings = testBindings()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.ServeAgent(w, r, "general", []string{"exec"})
			}))
			defer server.Close()
			opt := boundOptions()
			var starts atomic.Int32
			a := Agent{Server: server.URL, Dir: t.TempDir(), Logs: io.Discard, Info: scheduler.Agent{ID: "builder", Handlers: []string{"exec"}, Bindings: testBindings(), Capacity: opt.Resources}}
			a.Steps = engine.Registry{"exec": func(ctx context.Context, _ json.RawMessage) (engine.Result, error) {
				if !slices.Equal(engine.Placement(ctx).Bindings, opt.Bindings) {
					return engine.Result{}, errors.New("wrong bindings")
				}
				starts.Add(1)
				a.mu.Lock()
				a.conn.stop()
				a.mu.Unlock()
				if kind == "indeterminate" {
					return engine.Result{}, engine.ErrIndeterminate
				}
				return engine.Result{Cache: &engine.CacheInfo{Status: "bypass", Reason: "disabled"}}, engine.InvalidResult(errors.New("cleanup failed"))
			}}
			done := make(chan error, 1)
			go func() { done <- a.Run(ctx) }()
			defer func() {
				stop()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			run := engine.Run{ID: "job", Definition: "test", Bindings: h.Bindings, History: history, Scheduler: h.Scheduler, Offer: h.Offer,
				Steps: engine.Registry{"exec": unexpectedStart}}
			if err := h.Scheduler.Begin(run.ID, scheduler.Policy{}); err != nil {
				t.Fatal(err)
			}
			defer h.Scheduler.End(run.ID)
			var result engine.Result
			_, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
				if results == nil {
					return engine.Turn{
						Changes:  engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "exec"}}},
						Commands: []engine.Command{{ID: 1, Input: json.RawMessage(`{"argv":["private-command"]}`), Options: &opt, Retry: &engine.Retry{Attempts: 2}, Recovery: "repeat"}},
					}, nil
				}
				result = results[0]
				return engine.Turn{Output: json.RawMessage("null")}, nil
			})
			if err != nil || starts.Load() != 1 || result.Attempt != 1 || result.Failure == nil || result.Failure.Kind != kind {
				t.Fatalf("starts %d, result %+v, error %v", starts.Load(), result, err)
			}
			if kind == "invalid-result" {
				if c := result.Cache; c == nil || c.Status != "bypass" || c.Reason != "disabled" {
					t.Fatalf("lost cache bypass after cleanup failure: %+v", c)
				}
				waitAdoption(t, ctx, func() bool {
					entries, err := a.receiptFiles()
					return err == nil && len(entries) == 0
				})
				return
			}
			entries, err := a.receiptFiles()
			if err != nil || len(entries) != 1 {
				t.Fatal("indeterminate receipt acknowledged", err)
			}
			data, err := os.ReadFile(a.path(entries[0].Name()))
			if err != nil || strings.Contains(string(data), "private-command") || strings.Contains(string(data), "binding") {
				t.Fatal("private attempt data in receipt", err)
			}
			n := engine.Node{Invocation: engine.Invocation{ID: 1}, Agent: "builder", Attempts: 1}
			if _, _, err := l.lookup(ctx, run.ID, n); !errors.Is(err, engine.ErrIndeterminate) {
				t.Fatal("failed cleanup could age into repeat", err)
			}
		})
	}
}
