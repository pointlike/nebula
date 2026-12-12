package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"
	"nebula/internal/engine"
	"nebula/internal/local"
	"nebula/internal/scheduler"
)

// Hub owns connection generations. Socket loss stops new admission immediately;
// already authorized attempts can reconnect with the same session and receipt.
type Hub struct {
	Scheduler *scheduler.Scheduler
	Ledger    *Ledger
	History   engine.History
	Verify    func(context.Context, string, json.RawMessage) error
	mu        sync.Mutex
	peers     map[string]*peer
	drained   map[string]bool
	owners    map[scopeKey]*peer
	missing   map[string]*missing
	local     sampler
}
type peer struct {
	id, session  string
	conn         *link
	generation   string
	registered   bool
	draining     []string
	disconnected *time.Timer
	expired      chan struct{}
	pending      map[string]*offer
}
type offer struct {
	link     *link
	accepted chan frame
	complete chan outcome
	archives archiveGrant
	started  bool
	stopping bool
	faulted  bool
	verified bool
	log      func(string, string)
	live     *LiveUsage
}

func NewHub(s *scheduler.Scheduler, ledger *Ledger, h engine.History) *Hub {
	return &Hub{Scheduler: s, Ledger: ledger, History: h, peers: map[string]*peer{}, drained: map[string]bool{}, owners: map[scopeKey]*peer{}, missing: map[string]*missing{}}
}

func (h *Hub) Drain(id string, drain bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.Scheduler.Drain(id, drain); err != nil {
		return err
	}
	h.drained[id] = drain
	return nil
}

func (h *Hub) ServeAgent(w http.ResponseWriter, r *http.Request, pool string, allowed []string) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	l := connect(r.Context(), ws)
	defer l.stop()
	hello, err := l.read()
	if err != nil || hello.Type != "register" || hello.Version != protocol || hello.Agent == nil || !validToken(hello.Session) {
		return
	}
	a := *hello.Agent
	if a.ID == "" || a.ID == "local" || r.Header.Get(agentHeader) != a.ID {
		return
	}
	a.Pool = pool
	a.Handlers = slices.DeleteFunc(a.Handlers, func(name string) bool { return !slices.Contains(allowed, name) })
	if len(a.Handlers) == 0 {
		return
	}
	h.mu.Lock()
	p := h.peers[a.ID]
	resume := p != nil && p.registered
	if p == nil {
		p = &peer{generation: token(), id: a.ID, session: hello.Session, expired: make(chan struct{}), pending: make(map[string]*offer)}
		h.peers[a.ID] = p
	} else if p.session != hello.Session || p.conn != nil {
		h.mu.Unlock()
		return
	}
	p.conn = l
	p.draining = hello.Tokens
	if p.disconnected != nil {
		p.disconnected.Stop()
		p.disconnected = nil
	}
	l.send(frame{Type: "welcome", Version: protocol, Resume: resume, Pool: a.Pool})
	h.mu.Unlock()
	defer h.detach(p, l)
	renewed := time.Now()
	ready, err := l.read()
	if err != nil || ready.Type != "ready" {
		return
	}
	h.mu.Lock()
	if !resume {
		p.draining = nil
		if err := h.Scheduler.RegisterDrained(a, h.drained[a.ID]); err != nil {
			h.mu.Unlock()
			return
		}
		p.registered = true
	} else {
		p.draining = nil
		known := make(map[string]bool, len(hello.Tokens))
		for _, id := range hello.Tokens {
			known[id] = true
		}
		for id, o := range p.pending {
			if o.live != nil {
				o.live.At = 0 // Wait for this connection's first sample.
			}
			// The agent replays its spool before reading probes. An omitted
			// token alone is not proof of loss, nor permission to resend start.
			if o.started && !known[id] {
				l.send(frame{Type: "probe", Token: id})
			}
			if o.stopping {
				l.send(frame{Type: "cancel", Token: id})
			}
		}
		// If cancellation outlasted the coordinator's wait for a
		// response, stop the orphan before taking on more work.
		for _, id := range hello.Tokens {
			if p.pending[id] == nil && validToken(id) {
				p.draining = append(p.draining, id)
				l.send(frame{Type: "cancel", Token: id})
			}
		}
	}
	h.Scheduler.Drain(a.ID, h.drained[a.ID])
	h.mu.Unlock()
	for {
		m, err := l.read()
		if err != nil {
			// A receipt with an undecodable field is still evidence for
			// its token. Do not turn it into absence at lease expiry.
			if m.Type == "completed" && validToken(m.Token) {
				m = frame{Type: "completed", Token: m.Token}
			} else {
				if invalidFrame(err) {
					h.noteFault(p)
				}
				return
			}
		}
		if time.Since(renewed) >= heartbeat {
			h.mu.Lock()
			busy := len(p.pending) > 0
			h.mu.Unlock()
			if busy && h.Ledger.renew(r.Context(), p.generation) != nil {
				h.noteFault(p)
				return
			}
			renewed = time.Now()
		}
		if m.Type == "heartbeat" {
			if len(m.Reports) != 0 {
				h.recordUsage(p, m.Reports)
			}
			continue
		}
		if !validToken(m.Token) {
			h.noteFault(p)
			return
		}
		h.mu.Lock()
		o := p.pending[m.Token]
		if missing := h.missing[m.Token]; missing != nil && m.Type == "completed" && missing.agent == p.id && time.Now().Before(missing.expires) {
			select {
			case missing.result <- m.completion():
			default:
			}
			h.mu.Unlock()
			continue
		}
		if o != nil {
			switch m.Type {
			case "accepted", "rejected", "closed":
				select {
				case o.accepted <- m:
				default:
				}
			case "log":
				if o.started && o.log != nil && (m.Stream == "stdout" || m.Stream == "stderr") {
					o.log(m.Stream, m.Text)
				}
			case "lost", "completed":
				if o.started {
					o.archives = archiveGrant{}
					o.live = nil
					select {
					case o.complete <- m.completion():
					default:
					}
				}
			}
		}
		h.mu.Unlock()
		if o == nil && m.Type == "completed" && m.Outcome != nil {
			// A previous connection may have lost the ACK after SQLite committed.
			if h.Ledger.acknowledged(r.Context(), p.id, m.Token, h.History) {
				l.send(frame{Type: "ack", Token: m.Token})
			}
		}
	}
}

// A protocol or lease-store failure without a usable token is not evidence
// of transport loss. Keep waiting for receipts, but fail closed on expiry.
func (h *Hub) noteFault(p *peer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, o := range p.pending {
		if o.started {
			o.faulted = true
		}
	}
	for _, m := range h.missing {
		if m.agent == p.id && time.Now().Before(m.expires) {
			m.faulted = true
		}
	}
}

func (h *Hub) detach(p *peer, l *link) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p.conn != l {
		return
	}
	p.conn = nil
	h.Scheduler.Drain(p.id, true)
	var timer *time.Timer
	timer = time.AfterFunc(lease, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.peers[p.id] == p && p.conn == nil && p.disconnected == timer {
			delete(h.peers, p.id)
			h.Scheduler.Remove(p.id)
			close(p.expired)
		}
	})
	p.disconnected = timer
}

func (h *Hub) request(ctx context.Context, p *peer, m frame) (*offer, error) {
	o := &offer{accepted: make(chan frame, 1), complete: make(chan outcome, 1)}
	h.mu.Lock()
	l := p.conn
	o.link = l
	if l == nil || !l.send(m) {
		if h.peers[p.id] == p {
			h.Scheduler.Drain(p.id, true)
		}
		h.mu.Unlock()
		return nil, engine.ErrOfferLost
	}
	p.pending[m.Token] = o
	h.mu.Unlock()
	timer := time.NewTimer(heartbeat)
	defer timer.Stop()
	var err error
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case <-l.ctx.Done():
		err = engine.ErrOfferLost
	case <-timer.C:
		err = errors.New("agent did not accept assignment")
	case r := <-o.accepted:
		if r.Type == "accepted" && m.Type == "offer" {
			return o, nil
		}
		if r.Type != "closed" || m.Type != "close" {
			err = errors.New("agent declined assignment")
		} else if r.Error != "" {
			err = errors.New(r.Error)
		}
	}
	h.mu.Lock()
	delete(p.pending, m.Token)
	if err != nil && m.Type == "offer" {
		l.send(frame{Type: "cancel", Token: m.Token})
	}
	h.mu.Unlock()
	return nil, err
}

func (h *Hub) CloseScope(agent, run string, scope engine.ID) error {
	key := scopeKey{run, scope}
	h.mu.Lock()
	p := h.owners[key]
	delete(h.owners, key)
	h.mu.Unlock()
	if p == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), heartbeat)
	defer cancel()
	_, err := h.request(ctx, p, frame{Type: "close", Token: token(), Scope: scope, Run: run})
	return err
}

func (h *Hub) Offer(ctx context.Context, a engine.Assignment) (engine.Reservation, error) {
	h.mu.Lock()
	p := h.peers[a.Agent]
	if p != nil && a.Scope != 0 {
		k := scopeKey{a.Run, a.Scope}
		if old := h.owners[k]; old != nil && old != p {
			h.mu.Unlock()
			return engine.Reservation{}, errors.New("lost mutable workspace agent session")
		}
	}
	h.mu.Unlock()
	if p == nil {
		return engine.Reservation{}, engine.ErrOfferLost
	}
	if !fitsStart(a.Input) {
		return engine.Reservation{}, errors.New("agent input exceeds frame limit")
	}
	id := token()
	o, err := h.request(ctx, p, frame{Type: "offer", Token: id, Run: a.Run, Invocation: a.Invocation, Handler: a.Handler, Options: &a.Options, Scope: a.Scope})
	if err != nil {
		return engine.Reservation{}, err
	}
	archives := grantArchives(a.Handler, a.Input)
	release := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(p.pending, id)
		if !o.started && p.conn != nil {
			p.conn.send(frame{Type: "cancel", Token: id})
		}
	}
	start := func(ctx context.Context, _ json.RawMessage) (engine.Result, error) {
		if err := h.Ledger.authorize(ctx, id, p.generation, a); err != nil {
			return engine.Result{}, fmt.Errorf("%w: %v", engine.ErrIndeterminate, err)
		}
		m := frame{Type: "start", Token: id, Input: a.Input, TraceParent: local.TraceParent(ctx)}
		h.mu.Lock()
		// Release or a connection change during the durable write revokes
		// the offer. Only the accepting link can receive the command input.
		if p.pending[id] != o || p.conn != o.link || ctx.Err() != nil || !p.conn.send(m) {
			h.mu.Unlock()
			return engine.Result{}, lostOutcome(ctx)
		}
		o.started, o.archives = true, archives
		if a.Scope != 0 {
			h.owners[scopeKey{a.Run, a.Scope}] = p
		}
		o.log = func(stream, text string) { fmt.Fprint(engine.LogWriter(ctx, stream, io.Discard), text) }
		if a.Handler == "exec" || a.Handler == "workspace.exec" {
			o.live = &LiveUsage{Agent: a.Agent, Run: a.Run, Invocation: int(a.Invocation), Attempt: a.Attempt}
		}
		h.mu.Unlock()
		var result outcome
		select {
		case result = <-o.complete:
		case <-p.expired:
			// A queued completion precedes disconnection and wins the race.
			select {
			case result = <-o.complete:
			default:
				if !o.faulted {
					h.mu.Lock()
					defer h.mu.Unlock()
					return engine.Result{}, h.missingOutcome(ctx, a.Agent, id, time.Time{})
				}
			}
		case <-ctx.Done():
			h.mu.Lock()
			o.stopping = true
			if p.conn != nil {
				p.conn.send(frame{Type: "cancel", Token: id})
			}
			h.mu.Unlock()
			select {
			case result = <-o.complete:
			case <-time.After(heartbeat):
				return engine.Result{}, engine.ErrIndeterminate
			}
		}
		if result.Lost {
			h.mu.Lock()
			faulted := o.faulted
			h.mu.Unlock()
			if !faulted {
				return engine.Result{}, lostOutcome(ctx)
			}
		}
		r, err := h.decodeReceipt(ctx, id, a.Handler, result)
		o.verified = !errors.Is(err, engine.ErrIndeterminate)
		if err == nil {
			h.Scheduler.Remember(a.Agent, archives.input)
			if a.Handler == "exec" || a.Handler == "workspace.snapshot" {
				var ref struct{ Digest string }
				if json.Unmarshal(result.Output, &ref) == nil {
					h.Scheduler.Remember(a.Agent, ref.Digest)
				}
			}
		}
		return r, err
	}
	// The engine calls this only after the authoritative result commit.
	committed := func() {
		if !o.verified {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if p.conn != nil {
			p.conn.send(frame{Type: "ack", Token: id})
		}
	}
	return engine.Reservation{Start: start, Release: release, Committed: committed}, nil
}

type processError struct {
	message string
	code    int
}

func (e processError) Error() string { return e.message }
func (e processError) ExitCode() int { return e.code }
