package cluster

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"nebula/internal/engine"
	"nebula/internal/release"
	"nebula/internal/scheduler"
)

func TestNegotiateAgent(t *testing.T) {
	current := release.Current()
	old, future := current, current
	old.MaxProtocol = 5
	future.MinProtocol, future.MaxProtocol = 7, 8
	for _, tc := range []struct {
		version int
		build   *release.Manifest
		want    int
	}{
		{5, nil, 5},
		{4, nil, 0},
		{6, nil, 0},
		{5, &current, 6},
		{6, &current, 6},
		{5, &old, 5},
		{6, &old, 0},
		{7, &future, 0},
		{5, &release.Manifest{}, 0},
	} {
		reply, err := negotiateAgent(frame{Type: "register", Version: tc.version, Build: tc.build})
		if tc.want == 0 {
			if err == nil || reply.Type != "incompatible" || reply.Error == "" || reply.Version != 0 {
				t.Errorf("missing rejection for %+v: %+v (%v)", tc, reply, err)
			}
		} else if err != nil || reply.Type != "welcome" || reply.Version != tc.want ||
			tc.build != nil && (reply.Build == nil || *reply.Build != current) {
			t.Errorf("incorrect welcome for %+v: %+v (%v)", tc, reply, err)
		}
	}
	for _, m := range []frame{
		{Type: "welcome", Version: 4},
		{Type: "welcome", Version: 6},
		{Type: "welcome", Version: 5, Build: &current}, // downgrade
		{Type: "welcome", Version: 7, Build: &current},
		{Type: "welcome", Version: 6, Build: &future},
		{Type: "welcome", Version: 5, Build: &release.Manifest{}},
		{Type: "incompatible", Error: "private/key"},
	} {
		if err := checkWelcome(current, m); !errors.Is(err, errProtocol) || strings.Contains(err.Error(), "private") {
			t.Errorf("unsafe registration response %+v: %v", m, err)
		}
	}
}

func TestAgentHealth(t *testing.T) {
	dir := t.TempDir()
	var monitor healthMonitor
	monitor.check(dir, 0)
	if h := monitor.report(); h.Ready || h.Problem != spoolProblem {
		t.Fatalf("missing receipt directory: %+v", h)
	}
	spoolDir := filepath.Join(dir, "receipts")
	if err := os.Mkdir(spoolDir, 0700); err != nil {
		t.Fatal(err)
	}
	s := httptest.NewTLSServer(http.NotFoundHandler())
	defer s.Close()
	cert := s.Certificate()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{cert.Raw}}},
	}}}
	monitor.check(dir, certExpiry(client))
	if h := monitor.report(); !h.Ready || h.CertExpires != cert.NotAfter.UnixMicro() || h.Problem != "" {
		t.Fatalf("unexpected health: %+v", h)
	}
	monitor.spoolFailed()
	if h := monitor.report(); h.Ready || h.Problem != spoolProblem {
		t.Fatal("spool failure left agent ready")
	}
	monitor.check(dir, time.Now().Add(-time.Hour).UnixMicro())
	if h := monitor.report(); h.Ready || h.Problem != certProblem {
		t.Fatalf("expired certificate: %+v", h)
	}
	if entries, err := os.ReadDir(spoolDir); err != nil || len(entries) != 0 {
		t.Fatalf("probe left files behind: %v (%v)", entries, err)
	}
	monitor.check(filepath.Join(dir, "private"), 0)
	if h := monitor.report(); h.Ready || h.Problem != stateProblem {
		t.Fatalf("missing state directory: %+v", h)
	}
	for _, raw := range []string{
		`{"problem":"private/key","receipts":0}`, `{"ready":true,"receipts":-1}`, `{"ready":"yes"}`, `{"ready":true}`,
	} {
		var m frame
		if err := json.Unmarshal([]byte(`{"type":"completed","outcome":{"output":42},"health":`+raw+`}`), &m); err != nil ||
			string(m.completion().Output) != "42" || m.Health == nil || m.Health.Ready || m.Health.Problem != invalidProblem {
			t.Fatalf("bad health corrupted receipt or leaked data: %+v (%v)", m, err)
		}
	}
}

// Speak to the actual outbound agent, including registration, retirement of
// a pre-existing receipt and a usage heartbeat on the same connection.
func TestAgentRegistration(t *testing.T) {
	current := release.Current()
	for _, tc := range []struct {
		name  string
		reply frame
		fail  bool
	}{
		{"legacy", frame{Type: "welcome", Version: 5}, false},
		{"current", frame{Type: "welcome", Version: 6, Build: &current}, false},
		{"bindings", frame{Type: "welcome", Version: 6, Build: &current, BindingPins: testBindings()}, false},
		{"downgrade", frame{Type: "welcome", Version: 5, Build: &current}, true},
		{"rejected", frame{Type: "incompatible", Error: "private/key"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
			defer stop()
			incoming := make(chan *websocket.Conn)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				select {
				case incoming <- ws:
				case <-ctx.Done():
					ws.CloseNow()
				}
			}))
			defer server.Close()
			d := testExtension()
			a := &Agent{Server: server.URL, Dir: t.TempDir(), Logs: io.Discard, Extensions: extensionList{d},
				Info:  scheduler.Agent{ID: "builder", Handlers: []string{"echo", "exec", "demo.echo"}, Capacity: scheduler.Resources{CPUMillis: 1000}, Bindings: testBindings()},
				Steps: engine.Registry{"echo": unexpectedStart, "exec": unexpectedStart, "demo.echo": unexpectedStart}}
			id := token()
			if err := os.Mkdir(filepath.Dir(a.path(id)), 0700); err != nil {
				t.Fatal(err)
			}
			data := []byte(`{"type":"completed","token":"` + id + `","outcome":{"output":42}}`)
			if err := spool(a.path(id), data); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- a.Run(ctx) }()
			var ws *websocket.Conn
			select {
			case ws = <-incoming:
				defer ws.CloseNow()
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			read := func(kind string) frame {
				t.Helper()
				var m frame
				if err := wsjson.Read(ctx, ws, &m); err != nil || m.Type != kind {
					t.Fatalf("expected %s, got %q (%v)", kind, m.Type, err)
				}
				return m
			}
			send := func(m frame) {
				t.Helper()
				m.Epoch = 7
				if err := wsjson.Write(ctx, ws, m); err != nil {
					t.Fatal(err)
				}
			}
			hello := read("register")
			if hello.Version != 5 || hello.Build == nil || *hello.Build != current || !validToken(hello.Session) ||
				len(hello.Extensions) != 1 || hello.Extensions[0].Digest != d.Digest {
				t.Fatal("agent did not advertise its range in a legacy envelope")
			}
			send(tc.reply)
			if tc.fail {
				select {
				case <-incoming:
					t.Fatal("agent retried a definitive protocol rejection")
				case err := <-done:
					if !errors.Is(err, errProtocol) || strings.Contains(err.Error(), "private") {
						t.Fatalf("expected a safe, terminal protocol error, got %v", err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if _, err := os.Stat(filepath.Join(a.Dir, "epoch")); !os.IsNotExist(err) {
					t.Fatal("incompatible response installed an epoch")
				}
				if got, err := os.ReadFile(a.path(id)); err != nil || string(got) != string(data) {
					t.Fatal("incompatible response modified receipt")
				}
				return
			}
			check := func(m frame, count int) {
				t.Helper()
				if tc.reply.Version == 5 && m.Health != nil ||
					tc.reply.Version == 6 && (m.Health == nil || !m.Health.Ready || m.Health.Receipts != count) {
					t.Fatalf("unexpected %s health %+v", m.Type, m.Health)
				}
			}
			ready := read("ready")
			check(ready, 1)
			if ready.Epoch != 7 || read("completed").Token != id {
				t.Fatal("agent lost the epoch or receipt")
			}
			send(frame{Type: "ack", Token: id})
			send(frame{Type: "probe", Token: id})
			read("lost") // ordered after ACK
			a.mu.Lock()
			l := a.conn
			a.mu.Unlock()
			select {
			case l.reports <- []report{{Token: token()}}:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			check(read("heartbeat"), 0)
			for _, offer := range []struct {
				handler, pin, want string
				input              json.RawMessage
			}{
				{"demo.echo", "", "rejected", nil},
				{"demo.echo", strings.Repeat("b", 64), "rejected", nil},
				{"demo.echo", d.Digest, "rejected", json.RawMessage(`"too soon"`)},
				{"echo", d.Digest, "rejected", nil},
				{"echo", "", "accepted", nil},
				{"demo.echo", d.Digest, "accepted", nil},
			} {
				id := token()
				send(frame{Type: "offer", Run: "job", Invocation: 1, Handler: offer.handler, Token: id, Input: offer.input,
					ExtensionDigest: offer.pin, Options: &scheduler.Options{Resources: a.Info.Capacity}})
				want := offer.want
				if tc.reply.Version == 5 && offer.handler == "demo.echo" {
					want = "rejected"
				}
				if read(want).Token != id {
					t.Fatal("wrong offer token")
				}
				send(frame{Type: "cancel", Token: id})
			}
			// Even a correctly pinned offer needs an explicit v6 grant.
			opt, id := boundOptions(), token()
			send(frame{Type: "offer", Run: "job", Invocation: 1, Handler: "exec", Token: id,
				BindingPins: testBindings(), Options: &opt})
			want := "rejected"
			if len(tc.reply.BindingPins) != 0 {
				want = "accepted"
			}
			if read(want).Token != id {
				t.Fatal("wrong bound offer token")
			}
			send(frame{Type: "cancel", Token: id})
			stop()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
