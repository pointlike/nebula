package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"nebula/internal/binding"
	"nebula/internal/engine"
	"nebula/internal/extension"
	"nebula/internal/fleet"
	"nebula/internal/local"
	"nebula/internal/scheduler"
)

// Hub owns connection generations. Socket loss stops new admission immediately;
// already authorized attempts can reconnect with the same session and receipt.
type Hub struct {
	Scheduler  *scheduler.Scheduler
	Ledger     *Ledger
	History    engine.History
	Verify     func(context.Context, string, json.RawMessage) error
	Extensions []extension.Descriptor // immutable coordinator grants, including remote-only bundles
	Bindings   []binding.Capability   // immutable, name-sorted grants, including remote-only bindings
	// Lock-free coordinator snapshots. Recheck after the network handshake:
	// enrollment, disable or move can race the initial HTTP authentication.
	Authenticate func(id, key string) (pool string, ok bool)
	Registration func(id string) (pool string, disabled bool)
	// Set together before serving. The epoch is immutable for this hub.
	Epoch     int64
	Authority func() bool
	started   int64
	actions   sync.RWMutex // serialize operator writes and consistent rollout views
	mu        sync.Mutex
	peers     map[string]*peer
	holds     map[string]agentHolds
	records   map[string]*fleet.Agent
	owners    map[scopeKey]*peer
	missing   map[string]*missing
	local     sampler
}
type peer struct {
	id, session  string
	conn         *link
	generation   string
	grants       map[string]string // effective handler -> extension digest, or "" for built-ins
	bindings     bindingList
	fingerprint  string
	registered   bool
	retiring     bool // moved; remove this idle generation on detach
	ready        bool
	unchecked    bool // receipt arrived since the last spool report
	reason       string
	adopted      int
	draining     []string
	disconnected *time.Timer
	expired      chan struct{}
	pending      map[string]*offer
}
type offer struct {
	link       *link
	accepted   chan frame
	complete   chan outcome
	archives   archiveGrant
	started    bool
	stopping   bool
	timedOut   bool
	received   bool
	faulted    bool
	verified   bool
	log        func(string, string)
	progress   context.Context
	progressAt int64
	live       *LiveUsage
	recovery   *missing
}

func NewHub(s *scheduler.Scheduler, ledger *Ledger, h engine.History) *Hub {
	return &Hub{
		Scheduler: s, Ledger: ledger, History: h, started: time.Now().UnixMicro(),
		peers: map[string]*peer{}, holds: map[string]agentHolds{}, records: map[string]*fleet.Agent{},
		owners: map[scopeKey]*peer{}, missing: map[string]*missing{},
	}
}

func (h *Hub) current() bool {
	return h.Epoch == 0 || h.Authority != nil && h.Authority()
}

func (h *Hub) ServeAgent(w http.ResponseWriter, r *http.Request, pool string, allowed []string) {
	if !h.current() {
		http.Error(w, "coordinator unavailable", http.StatusServiceUnavailable)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	l := connect(r.Context(), ws, h.Epoch, h.Authority)
	defer l.stop()
	hello, err := l.readHello()
	if err != nil || hello.Type != "register" || hello.Agent == nil || len(hello.BindingPins) != 0 || !validToken(hello.Session) ||
		hello.Epoch < 0 || hello.Epoch > h.Epoch || !h.current() {
		return
	}
	a := *hello.Agent
	if a.ID == "" || a.ID == "local" || r.Header.Get(agentHeader) != a.ID || !boundedAgent(a) {
		return
	}
	welcome, err := negotiateAgent(hello)
	if err != nil {
		// The asynchronous control queue would race the deferred close.
		ctx, cancel := context.WithTimeout(l.ctx, heartbeat)
		defer cancel()
		welcome.Epoch = h.Epoch
		wsjson.Write(ctx, ws, welcome)
		return
	}
	a.Pool = pool
	handlers, grants := h.matchHandlers(a.Handlers, allowed, hello.Extensions, welcome.Version)
	a.Handlers = handlers
	a.Bindings = h.matchBindings(a.Bindings, welcome.Version)
	if len(a.Handlers) == 0 && len(hello.Extensions) == 0 || a.Normalize() != nil {
		return
	}
	fp := fingerprint(a, hello.Extensions...)
	h.mu.Lock()
	if h.Authenticate != nil {
		key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if current, ok := h.Authenticate(a.ID, key); !ok || current != pool {
			h.mu.Unlock()
			return
		}
	}
	p := h.peers[a.ID]
	if p != nil && p.session != hello.Session && h.replaceable(p) {
		p.disconnected.Stop()
		h.removePeer(p)
		p = nil
	}
	resume := p != nil && p.registered
	old := h.records[a.ID]
	if p == nil {
		p = &peer{generation: token(), id: a.ID, session: hello.Session, expired: make(chan struct{}), pending: make(map[string]*offer),
			grants: grants, bindings: a.Bindings, fingerprint: fp}
		h.peers[a.ID] = p
	} else if p.session != hello.Session || p.conn != nil || p.fingerprint != fp {
		// Resumed leases (including a lost adoption welcome) still refer
		// to the original registration. Never inherit a different pin.
		h.mu.Unlock()
		return
	}
	p.conn = l
	p.reason = "connection closed"
	p.draining = hello.Tokens
	if p.disconnected != nil {
		p.disconnected.Stop()
		p.disconnected = nil
	}
	h.mu.Unlock()
	defer h.detach(p, l)
	welcome.Resume, welcome.Pool, welcome.BindingPins = resume, a.Pool, p.bindings
	if h.Epoch > 0 && !resume && len(hello.Tokens) != 0 {
		welcome.Tokens, err = h.adopt(l.ctx, p, hello.Tokens)
		if err != nil {
			return
		}
	}
	if !l.send(welcome) {
		return
	}
	renewed := time.Now()
	ready, err := l.read()
	if err != nil || ready.Type != "ready" || ready.Epoch != h.Epoch || !h.current() {
		return
	}
	if resume {
		// The resumed leases still refer to the original registration.
		a = old.Agent
	}
	record, err := h.registration(l.ctx, old, fleet.Agent{AgentState: scheduler.AgentState{Agent: a},
		Protocol: welcome.Version, Fingerprint: fp, Extensions: hello.Extensions}, hello.Build, ready.Health)
	if err != nil || !h.current() {
		return
	}
	h.mu.Lock()
	if !resume {
		if err := h.Scheduler.RegisterDrained(record.Agent, true); err != nil {
			h.mu.Unlock()
			return
		}
		p.registered = true
	}
	h.records[p.id] = record
	p.unchecked = false
	p.draining = nil
	// A cancellation can race the first adoption handshake as well as a
	// same-session reconnect. The agent replays receipts before probing.
	if resume || p.adopted > 0 {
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
				l.send(frame{Type: "cancel", Token: id, TimedOut: o.timedOut})
			}
		}
	}
	if resume {
		// If cancellation outlasted the coordinator's wait for a
		// response, stop the orphan before taking on more work.
		for _, id := range hello.Tokens {
			if p.pending[id] == nil && validToken(id) {
				p.draining = append(p.draining, id)
				l.send(frame{Type: "cancel", Token: id})
			}
		}
	}
	p.ready = true
	// Install maintenance atomically with removing the registration gate.
	h.applyGate(a.ID)
	h.mu.Unlock()
	for {
		m, err := l.read()
		if !h.current() {
			return
		}
		if err != nil {
			// A receipt with an undecodable field is still evidence for
			// its token. Do not turn it into absence at lease expiry.
			if m.Type == "completed" && validToken(m.Token) {
				m = frame{Type: "completed", Token: m.Token}
			} else {
				if invalidFrame(err) {
					h.noteFault(p)
				} else if errors.Is(err, context.DeadlineExceeded) {
					p.reason = "heartbeat timeout"
				}
				return
			}
		}
		if time.Since(renewed) >= heartbeat {
			if err := h.renew(l.ctx, p); err != nil {
				h.noteFault(p)
				p.reason = "lease renewal failed"
				return
			}
			renewed = time.Now()
		}
		if m.Type == "heartbeat" {
			if err := h.reportHealth(l.ctx, p, m.Health); err != nil {
				p.reason = "health update failed"
				return
			}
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
		if m.Type == "completed" {
			p.unchecked = true
		}
		if o == nil && (m.Type == "completed" || m.Type == "lost") {
			if i := slices.Index(p.draining, m.Token); i >= 0 {
				p.draining = slices.Delete(p.draining, i, i+1)
				h.applyGate(p.id)
			}
		}
		if h.receiveMissing(p, m, o) {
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
					o.received = true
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
			// A previous connection may have lost the ACK after commit.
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
	p.reason = "protocol error"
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
	if p.conn != l {
		h.mu.Unlock()
		return
	}
	p.conn = nil
	p.ready = false
	h.Scheduler.Drain(p.id, true)
	var offline fleet.Agent
	if a := h.records[p.id]; a != nil && a.Connected {
		a.Connected, a.Healthy, a.Problem = false, false, p.reason
		addEvent(a, "disconnected", p.reason)
		offline = *a
	}
	if p.retiring {
		h.removePeer(p)
	} else {
		var timer *time.Timer
		timer = time.AfterFunc(lease, func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.peers[p.id] == p && p.conn == nil && p.disconnected == timer {
				h.removePeer(p)
			}
		})
		p.disconnected = timer
	}
	h.mu.Unlock()
	if offline.ID != "" && h.current() {
		// Stop the writer before waiting for storage. A lost transport
		// has usually already canceled the request.
		l.stop()
		ctx, cancel := context.WithTimeout(context.Background(), heartbeat)
		defer cancel()
		h.Ledger.saveAgent(ctx, offline)
	}
}

func (h *Hub) removePeer(p *peer) {
	delete(h.peers, p.id)
	h.Scheduler.Remove(p.id)
	close(p.expired)
}

func (h *Hub) request(ctx context.Context, p *peer, m frame) (*offer, error) {
	o := &offer{accepted: make(chan frame, 1), complete: make(chan outcome, 1)}
	h.mu.Lock()
	l := p.conn
	o.link = l
	if m.Type == "offer" && h.blocked(p, m) {
		h.mu.Unlock()
		return nil, engine.ErrOfferLost
	}
	if l == nil || p.adopted > 0 || (h.Epoch > 0 || m.ExtensionDigest != "" || len(m.BindingPins) != 0) && !p.ready || !l.send(m) {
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
	digest, ok := p.grants[a.Handler]
	if !ok {
		return engine.Reservation{}, engine.ErrOfferLost
	}
	var pins bindingList
	if len(a.Options.Bindings) != 0 {
		if a.Run == "" || a.Invocation <= 0 || a.Scope != 0 || a.Options.ValidateFor(a.Handler) != nil {
			return engine.Reservation{}, errors.New("invalid binding assignment")
		}
		pins, ok = bindingPins(p.bindings, a.Options.Bindings)
		if !ok {
			return engine.Reservation{}, engine.ErrOfferLost
		}
	}
	if !fitsStart(a.Input) {
		return engine.Reservation{}, errors.New("agent input exceeds frame limit")
	}
	id := token()
	o, err := h.request(ctx, p, frame{Type: "offer", Token: id, Run: a.Run, Invocation: a.Invocation, Handler: a.Handler,
		ExtensionDigest: digest, BindingPins: pins, Options: &a.Options, Scope: a.Scope})
	if err != nil {
		return engine.Reservation{}, err
	}
	archives := grantArchives(a.Handler, a.Input)
	release := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(p.pending, id)
		if o.stopping && !o.received && h.peers[p.id] == p {
			// Timing out a cancellation is not proof the agent is idle.
			p.draining = append(p.draining, id)
			h.applyGate(p.id)
		}
		if !o.started && p.conn != nil {
			p.conn.send(frame{Type: "cancel", Token: id})
		}
	}
	start := func(ctx context.Context, _ json.RawMessage) (engine.Result, error) {
		if !h.current() {
			return engine.Result{}, engine.ErrIndeterminate
		}
		if err := h.Ledger.authorizeGrant(ctx, id, p.generation, a, archives); err != nil {
			if errors.Is(err, context.DeadlineExceeded) && context.Cause(ctx) == engine.ErrAttemptTimeout {
				// No start could have been sent. Release revokes the offer.
				return engine.Result{}, engine.ErrAttemptTimeout
			}
			return engine.Result{}, fmt.Errorf("%w: %v", engine.ErrIndeterminate, err)
		}
		m := frame{Type: "start", Token: id, Input: a.Input, TraceParent: local.TraceParent(ctx)}
		h.mu.Lock()
		if a.Options.TimeoutMs != 0 {
			m.TimeoutUs = a.Options.TimeoutMs * 1000
			if deadline := engine.AttemptDeadline(ctx); deadline != 0 {
				m.TimeoutUs = min(m.TimeoutUs, deadline-time.Now().UnixMicro())
				if m.TimeoutUs <= 0 {
					h.mu.Unlock()
					return engine.Result{}, engine.ErrAttemptTimeout
				}
			}
		}
		// Release or a connection change during the durable write revokes
		// the offer. Only the accepting link can receive the command input.
		if p.pending[id] != o || p.conn != o.link || ctx.Err() != nil || !p.conn.send(m) {
			h.mu.Unlock()
			if !h.current() {
				return engine.Result{}, engine.ErrIndeterminate
			}
			if context.Cause(ctx) == engine.ErrAttemptTimeout {
				return engine.Result{}, engine.ErrAttemptTimeout
			}
			return engine.Result{}, lostOutcome(ctx)
		}
		o.started, o.archives = true, archives
		if a.Scope != 0 {
			h.owners[scopeKey{a.Run, a.Scope}] = p
		}
		if len(a.Options.Bindings) == 0 {
			o.log = func(stream, text string) { fmt.Fprint(engine.LogWriter(ctx, stream, io.Discard), text) }
			o.progress = ctx
		}
		if a.Handler == "exec" || a.Handler == "workspace.exec" || digest != "" {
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
			if !h.current() || h.Epoch > 0 && context.Cause(ctx) == engine.ErrShutdown {
				return engine.Result{}, engine.ErrIndeterminate
			}
			h.mu.Lock()
			o.stopping = true
			o.timedOut = context.Cause(ctx) == engine.ErrAttemptTimeout
			if p.conn != nil {
				p.conn.send(frame{Type: "cancel", Token: id, TimedOut: o.timedOut})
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
		r, err := h.decodeReceipt(ctx, id, a.Handler, result, a.Options.Bindings)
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
