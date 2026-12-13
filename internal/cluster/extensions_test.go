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
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"nebula/internal/engine"
	"nebula/internal/extension"
	"nebula/internal/local"
	"nebula/internal/release"
	"nebula/internal/scheduler"
)

func testExtension() extension.Descriptor {
	return extension.Descriptor{Name: "demo", Version: "1.0", Protocol: extension.Protocol,
		Digest: strings.Repeat("a", 64), Handlers: []string{"demo.echo"}}
}

func unexpectedStart(context.Context, json.RawMessage) (engine.Result, error) {
	return engine.Result{}, errors.New("unexpected local execution")
}

func TestExtensionRegistrationEnvelope(t *testing.T) {
	descriptor, err := json.Marshal(testExtension())
	if err != nil {
		t.Fatal(err)
	}
	for _, wire := range []string{
		`[{"command":["private"],` + string(descriptor[1:]) + `]`,
		`[` + strings.Repeat(" ", 64<<10) + `]`,
		`null`,
	} {
		var m frame
		err := json.Unmarshal([]byte(`{"type":"register","extensions":`+wire+`}`), &m)
		if !errors.Is(err, errExtensions) || strings.Contains(err.Error(), "private") {
			t.Fatalf("unsafe descriptor envelope: %v", err)
		}
	}
}

// The same grant controls placement, direct offers, and live adoption. A
// rejected claim must not keep an old task alive or disable the built-in.
func TestExtensionRegistration(t *testing.T) {
	d := testExtension()
	d.Handlers = append(d.Handlers, "demo.hidden") // installed and expected, but not granted by allowed
	other, version, digest, forged := d, d, d, d
	other.Name = "other"
	version.Version = "2"
	digest.Digest = strings.Repeat("b", 64)
	forged.Handlers = []string{"demo.echo", "demo.extra"}
	build := release.Current()
	for _, tc := range []struct {
		name      string
		installed extensionList
		legacy    bool
		granted   bool
	}{
		{"match", extensionList{d}, false, true},
		{"missing", nil, false, false},
		{"different-name", extensionList{other}, false, false},
		{"different-version", extensionList{version}, false, false},
		{"same-version-different-code", extensionList{digest}, false, false},
		{"forged-handler-list", extensionList{forged}, false, false},
		{"legacy", extensionList{d}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			l, history := testLedger(t)
			h := NewHub(scheduler.New(scheduler.Config{}), l, history)
			h.Extensions, h.Epoch, h.Authority = extensionList{d}, 2, func() bool { return true }
			id := token()
			a := engine.Assignment{Run: "job", Agent: "builder", Handler: "demo.echo", Invocation: 1, Attempt: 1}
			n := engine.Node{Invocation: engine.Invocation{ID: a.Invocation, Name: "demo", Handler: a.Handler}, Agent: a.Agent, Status: engine.Dispatched, Attempts: 1}
			if err := l.authorize(ctx, id, token(), a); err != nil {
				t.Fatal(err)
			}
			if err := h.Expect(ctx, a.Run, engine.Trace{Nodes: []engine.Node{n}}); err != nil {
				t.Fatal(err)
			}
			defer h.EndRecovery(a.Run)
			hello := frame{Type: "register", Version: 5, Build: &build, Session: token(), Tokens: []string{id}, Extensions: tc.installed,
				Agent: &scheduler.Agent{ID: a.Agent, Handlers: []string{"echo", a.Handler, "demo.hidden", "demo.extra", "*"}}}
			if tc.legacy {
				hello.Build = nil
			}
			ws, welcome, disconnect := enroll(t, ctx, h, hello, &agentHealth{Ready: true}, "echo", a.Handler, "demo.extra", "*")
			defer disconnect()
			got := inventory(t, h)[0]
			want := []string{"echo"}
			if tc.granted {
				want = append(want, a.Handler)
			}
			if !slices.Equal(got.Handlers, want) || !slices.EqualFunc(got.Extensions, tc.installed, extension.Descriptor.Equal) ||
				!slices.Equal(h.Scheduler.Agents()[0].Handlers, want) {
				t.Fatalf("incorrect registration: %+v", got)
			}
			if !tc.granted {
				if len(welcome.Tokens) != 0 {
					t.Fatal("adopted an incompatible task")
				}
				if _, err := h.Offer(ctx, a); !errors.Is(err, engine.ErrOfferLost) {
					t.Fatalf("incompatible agent received an offer: %v", err)
				}
				return
			}
			if !slices.Equal(welcome.Tokens, []string{id}) {
				t.Fatal("failed to adopt a pinned extension")
			}
			receipt := frame{Type: "completed", Token: id, Outcome: &outcome{Error: "invalid stdout", InvalidResult: true}}
			if err := wsjson.Write(ctx, ws, receipt); err != nil {
				t.Fatal(err)
			}
			r, err := h.Reconcile(ctx, a.Run, n)
			if err != nil || !engine.IsInvalidResult(r.Failure) || r.Committed == nil {
				t.Fatalf("invalid result was not recoverable: %+v %v", r, err)
			}
			r.Committed()
			var ack frame
			if err := wsjson.Read(ctx, ws, &ack); err != nil || ack.Type != "ack" || ack.Token != id {
				t.Fatalf("missing receipt acknowledgment: %+v %v", ack, err)
			}
		})
	}
}

func TestExtensionSessionAndInventory(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	l, history := testLedger(t)
	h := NewHub(scheduler.New(scheduler.Config{}), l, history)
	d, extra := testExtension(), testExtension()
	extra.Name, extra.Handlers = "extra", []string{"extra.work"}
	h.Extensions = extensionList{d}
	build := release.Current()
	hello := frame{Type: "register", Version: 5, Build: &build, Session: token(), Extensions: extensionList{extra, d},
		Agent: &scheduler.Agent{ID: "builder", Handlers: []string{"echo", "demo.echo", "extra.work"}}}
	allowed := []string{"echo", "demo.echo", "extra.work"}
	good := &agentHealth{Ready: true}
	_, _, disconnect := enroll(t, ctx, h, hello, good, allowed...)
	first := inventory(t, h)[0]
	if !slices.Equal(first.Handlers, []string{"echo", "demo.echo"}) ||
		!slices.EqualFunc(first.Extensions, extensionList{d, extra}, extension.Descriptor.Equal) {
		t.Fatalf("ungranted extension enabled or lost: %+v", first)
	}
	first.Extensions[0].Handlers[0], first.Extensions[1].Name = "changed", "changed"
	if got := inventory(t, h)[0]; !slices.EqualFunc(got.Extensions, extensionList{d, extra}, extension.Descriptor.Equal) {
		t.Fatal("snapshot mutated the active registration")
	}
	disconnect()

	// Neither a malformed initial registration nor a changed pin on the
	// same session may receive a welcome, even before the ready barrier.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeAgent(w, r, "general", allowed)
	}))
	defer server.Close()
	drift, invalid := d, d
	drift.Digest, invalid.Protocol = strings.Repeat("b", 64), 2
	for _, tc := range []struct {
		list   extensionList
		resume bool
	}{
		{extensionList{extra, drift}, true},
		{nil, true},
		{extensionList{d, d}, false},
		{extensionList{invalid}, false},
	} {
		bad := hello
		bad.Extensions = tc.list
		if !tc.resume {
			bad.Agent, bad.Session = &scheduler.Agent{ID: "new", Handlers: []string{"echo"}}, token()
		}
		ws, _, err := websocket.Dial(ctx, server.URL, &websocket.DialOptions{HTTPHeader: http.Header{agentHeader: []string{bad.Agent.ID}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := wsjson.Write(ctx, ws, bad); err != nil {
			t.Fatal(err)
		}
		_, _, err = ws.Read(ctx)
		ws.CloseNow()
		if err == nil || ctx.Err() != nil {
			t.Fatalf("invalid registration was not rejected: %+v (%v)", tc.list, err)
		}
	}
	hello.Extensions = extensionList{d, extra}
	ws, welcome, disconnect := enroll(t, ctx, h, hello, good, allowed...)
	if !welcome.Resume {
		t.Fatal("reordered descriptors lost an unchanged session")
	}
	done := make(chan error, 1)
	go func() {
		res, err := h.Offer(ctx, engine.Assignment{Agent: "builder", Run: "job", Handler: "demo.echo",
			Invocation: 1, Attempt: 1, Input: json.RawMessage(`"private"`)})
		if err == nil {
			res.Release()
		}
		done <- err
	}()
	var offer frame
	if err := wsjson.Read(ctx, ws, &offer); err != nil || offer.Type != "offer" || offer.ExtensionDigest != d.Digest ||
		offer.Handler != "demo.echo" || len(offer.Input) != 0 || len(offer.Extensions) != 0 {
		t.Fatalf("expected a metadata-only pinned offer: %+v %v", offer, err)
	}
	if err := wsjson.Write(ctx, ws, frame{Type: "accepted", Token: offer.Token}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	disconnect()

	next := NewHub(scheduler.New(scheduler.Config{}), l, history)
	next.Extensions = extensionList{d, extra}
	if err := next.Scheduler.Register(scheduler.Agent{ID: "local", Handlers: []string{"echo", "demo.echo"}}); err != nil {
		t.Fatal(err)
	}
	if err := next.RestoreHolds(ctx); err != nil {
		t.Fatal(err)
	}
	got := inventory(t, next)
	if len(got) != 2 || got[0].Connected || got[0].Fingerprint != first.Fingerprint ||
		!slices.EqualFunc(got[0].Extensions, extensionList{d, extra}, extension.Descriptor.Equal) ||
		!slices.EqualFunc(got[1].Extensions, extensionList{d}, extension.Descriptor.Equal) {
		t.Fatalf("restored or embedded inventory: %+v", got)
	}
	got[1].Extensions[0].Handlers[0] = "changed"
	got[0].Extensions[1].Digest = drift.Digest
	if inventory(t, next)[1].Extensions[0].Handlers[0] != "demo.echo" ||
		fingerprint(got[0].Agent, got[0].Extensions...) == got[0].Fingerprint {
		t.Fatal("mutable local inventory or fingerprint ignored ungranted bundle drift")
	}
	got[0].Extensions[1].Digest = "bad"
	addEvent(&got[0], "changed", "")
	if err := l.saveAgent(ctx, got[0]); err != nil {
		t.Fatal(err)
	}
	if err := next.RestoreHolds(ctx); err == nil {
		t.Fatal("restored corrupt descriptor")
	}
}

func TestExtensionInvalidResultFences(t *testing.T) {
	h := &Hub{Extensions: extensionList{testExtension()}}
	valid := outcome{InvalidResult: true, Error: "invalid stdout"}
	for _, handler := range []string{"exec", "echo", "other.echo"} {
		if _, err := h.decode(t.Context(), handler, valid); !errors.Is(err, engine.ErrIndeterminate) {
			t.Fatalf("accepted extension-only outcome for %s: %v", handler, err)
		}
	}
	for _, bad := range []outcome{
		{InvalidResult: true},
		{InvalidResult: true, Error: "bad", Output: json.RawMessage("null")},
		{InvalidResult: true, Error: "bad", Code: new(int)},
		{InvalidResult: true, Error: "bad", Invalid: true},
		{InvalidResult: true, Error: "bad", Canceled: true},
		{InvalidResult: true, Error: "bad", Lost: true},
	} {
		if _, err := h.decode(t.Context(), "demo.echo", bad); !errors.Is(err, engine.ErrIndeterminate) || errors.Is(err, engine.ErrOutcomeLost) {
			t.Fatalf("contradictory extension receipt: %+v (%v)", bad, err)
		}
	}
}

func TestRemoteInvalidExtensionStdout(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("requires sh")
	}
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	dir := t.TempDir()
	const manifest = `{"name":"demo","version":"1.0","protocol":1,"handlers":{
		"demo.echo":{"command":["sh","-c","read -r request; echo \"$request\" >&2; echo not-json"]}}}`
	if err := os.WriteFile(filepath.Join(dir, "extension.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	b, err := extension.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	l, history := testLedger(t)
	h := NewHub(scheduler.New(scheduler.Config{}), l, history)
	h.Extensions = extensionList{b.Descriptor()}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeAgent(w, r, "general", []string{"demo.echo"})
	}))
	defer server.Close()
	a := Agent{Server: server.URL, Dir: t.TempDir(), Logs: io.Discard, Extensions: extensionList{b.Descriptor()},
		Info:  scheduler.Agent{ID: "builder", Handlers: []string{"demo.echo"}, Capacity: scheduler.Resources{CPUMillis: 1000}},
		Steps: engine.Registry{"demo.echo": local.Runner{TempDir: t.TempDir()}.Extension(b, "demo.echo")}}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	var stderr strings.Builder
	run := engine.Run{
		ID: "job", Definition: b.Descriptor().Digest, History: history, Scheduler: h.Scheduler, Offer: h.Offer,
		Steps: engine.Registry{"demo.echo": unexpectedStart},
		Observe: func(o engine.Observation) {
			if o.Stream == "stderr" {
				stderr.Write(o.Bytes)
			}
		},
	}
	if err := h.Scheduler.Begin(run.ID, scheduler.Policy{}); err != nil {
		t.Fatal(err)
	}
	defer h.Scheduler.End(run.ID)
	var result engine.Result
	_, err = run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
		if results == nil {
			return engine.Turn{
				Changes:  engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "demo.echo"}}},
				Commands: []engine.Command{{ID: 1, Input: json.RawMessage("42"), Retry: &engine.Retry{Attempts: 2}, Recovery: "repeat"}},
			}, nil
		}
		result = results[0]
		return engine.Turn{Output: json.RawMessage("null")}, nil
	})
	if err != nil || result.Attempt != 1 || result.Failure == nil || result.Failure.Kind != "invalid-result" ||
		result.Usage == nil || result.Usage.ProcessUs == 0 || strings.Contains(result.Error, "not-json") {
		t.Fatalf("invalid stdout should settle once with process usage: %+v (%v)", result, err)
	}
	var request struct {
		Input          int
		IdempotencyKey string
	}
	if json.Unmarshal([]byte(stderr.String()), &request) != nil || request.Input != 42 ||
		request.IdempotencyKey != engine.IdempotencyKey(engine.WithInvocation(ctx, run.ID, 1)) {
		t.Fatal("lost stderr or invocation identity")
	}
	waitAdoption(t, ctx, func() bool {
		entries, err := a.receiptFiles()
		return err == nil && len(entries) == 0
	})
}
