package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

func TestCommandInputRequiresDurableStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ledger, history := testLedger(t)
	h := NewHub(scheduler.New(scheduler.Config{}), ledger, history)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeAgent(w, r, "general", []string{"echo"})
	}))
	defer server.Close()
	ws := connectPeer(t, ctx, server.URL, "builder", token())
	defer ws.CloseNow()
	read := func(want string) frame {
		t.Helper()
		var m frame
		if err := wsjson.Read(ctx, ws, &m); err != nil || m.Type != want {
			t.Fatalf("want %s, got %s: %v", want, m.Type, err)
		}
		return m
	}
	a := engine.Assignment{
		Agent: "builder", Run: "job", Invocation: 1, Attempt: 1, Handler: "echo",
		Input: json.RawMessage(`{"secret":"only-at-start"}`),
	}
	// Revoking a reservation permits a new offer. Once authorized, the
	// exact same attempt must fail the ledger fence on the third offer.
	for _, mode := range []string{"revoked", "authorized", "duplicate"} {
		done := make(chan error, 1)
		go func() {
			res, err := h.Offer(ctx, a)
			if err == nil {
				if mode != "revoked" {
					_, err = res.Start(ctx, nil)
				}
				res.Release()
			}
			done <- err
		}()
		offer := read("offer")
		if len(offer.Input) != 0 || offer.Handler != a.Handler || offer.Options == nil {
			t.Fatal("expected a metadata-only offer")
		}
		if err := wsjson.Write(ctx, ws, frame{Type: "accepted", Token: offer.Token}); err != nil {
			t.Fatal(err)
		}
		if mode == "authorized" {
			start := read("start")
			n := engine.Node{Invocation: engine.Invocation{ID: a.Invocation}, Agent: a.Agent, Attempts: a.Attempt}
			id, _, err := ledger.lookup(ctx, a.Run, n)
			if err != nil || id != offer.Token || start.Token != id || !bytes.Equal(start.Input, a.Input) {
				t.Fatal("start did not match the durable attempt and command")
			}
			if err := wsjson.Write(ctx, ws, frame{Type: "completed", Token: id, Outcome: &outcome{Output: json.RawMessage("null")}}); err != nil {
				t.Fatal(err)
			}
		} else if m := read("cancel"); m.Token != offer.Token || len(m.Input) != 0 {
			t.Fatal("expected a cancellation without command data")
		}
		err := <-done
		if mode == "duplicate" && !errors.Is(err, engine.ErrIndeterminate) || mode != "duplicate" && err != nil {
			t.Fatalf("%s: unexpected result: %v", mode, err)
		}
	}
}
