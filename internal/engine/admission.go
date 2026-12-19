package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"nebula/internal/binding"
	"nebula/internal/scheduler"
)

// An offer may reserve a remote slot, but must never start the work.
// Start is called only after the journal authorizes this exact attempt.
type Assignment struct {
	Run, Agent, Handler string
	Invocation, Scope   ID
	Attempt             int
	Input               json.RawMessage
	Options             scheduler.Options
}

type Reservation struct {
	Start     Handler
	Release   func()
	Committed func() // Acknowledge only a durably recorded outcome.
}

// An offer can be retried before authorization. No start message has
// been sent and no physical attempt has been consumed.
var ErrOfferLost = errors.New("agent disconnected before authorization")

type proposal struct {
	Reservation
	lease *scheduler.Lease
	err   error
}

func (p proposal) release() {
	if p.Release != nil {
		p.Release()
	}
	p.lease.Release()
}

type localAgent struct {
	scheduler.Agent
	next atomic.Uint64
}

// UseLocalScheduler lets a standalone tree share one placement and admission
// budget. Copy the configured Run for each child. Standalone runs without
// children or scheduling metadata still use the FIFO fast path.
func (r *Run) UseLocalScheduler() error {
	if r.Scheduler != nil {
		return nil
	}
	local := r.grants()
	local.ID, local.OS, local.Arch, local.Pool = "local", runtime.GOOS, runtime.GOARCH, "general"
	local.Handlers = []string{"*"}
	local.Capacity.CPUMillis = int64(runtime.GOMAXPROCS(0)) * 1000
	local.MaxConcurrent = r.Parallelism
	pool := scheduler.New(scheduler.Config{})
	if err := pool.Register(local); err != nil {
		return err
	}
	r.Scheduler, r.local = pool, &localAgent{Agent: local}
	return nil
}

// Replay reconstructs the original command bytes (not optional previews).
// Discard each as soon as its authorization appears. A prefix can end after
// a partial completion, with older, still-ready siblings in several turns.
func (s *execution) remember(commands []Command) {
	if s.positions == nil {
		s.positions = make(map[ID]int)
	}
	for _, cmd := range commands {
		s.positions[cmd.ID] = len(s.recovered)
		s.recovered = append(s.recovered, cmd)
	}
}

func (s *execution) replayAuthorization(ctx context.Context) error {
	e := s.past[s.version]
	if err := s.commit(ctx, Event{Kind: Authorized, Authorizations: e.Authorizations}); err != nil {
		return err
	}
	for _, a := range e.Authorizations {
		s.forgetReady(a.Invocation)
	}
	return nil
}

func (s *execution) forgetReady(id ID) {
	s.recovered[s.positions[id]] = Command{}
	delete(s.positions, id)
	if len(s.positions) == 0 {
		s.recovered = s.recovered[:0]
	}
}

func (s *execution) recoverReady(commands []Command) ([]Command, error) {
	if len(s.recovered) == 0 {
		return commands, nil
	}
	if err := s.run.UseLocalScheduler(); err != nil {
		return nil, err
	}
	batch := make([]Command, 0, len(s.positions)+len(commands))
	for _, cmd := range s.recovered {
		if cmd.ID == 0 {
			continue
		}
		n := &s.trace.Nodes[cmd.ID-1]
		// A live mixed turn bound its scopes before delivering inherited
		// results. Only replayed commands need to recreate that binding.
		scope := s.run.active[n.Parent]
		if s.run.Steps[n.target()] == nil && (scope == nil || scope.busy != cmd.ID) {
			if cmd.mayRetry() {
				return nil, fmt.Errorf("missing handler for retry of invocation %d", cmd.ID)
			}
			if err := s.run.bind(s.trace.Nodes, nil, nil, &n.Invocation); err != nil {
				return nil, err
			}
		}
		batch = append(batch, cmd)
	}
	s.recovered, s.positions = nil, nil
	return append(batch, commands...), nil
}

// Do not reveal whether the coordinator declares a name before checking the
// run's access. Recovered work must pass the same checks as fresh commands.
func (s *execution) checkBindings(handler string, requests []binding.Request) error {
	r := &s.run
	if r.Scheduler != nil && r.local == nil && !r.Scheduler.AllowsBindings(r.ID, requests) {
		return scheduler.ErrAccess
	}
	if !s.checkedBindings {
		if err := binding.ValidateCapabilities(r.Bindings); err != nil {
			return err
		}
		s.checkedBindings = true
	}
	if !binding.Matches(r.Bindings, requests) {
		return errors.New("binding not declared or type mismatch")
	}
	if r.Steps[handler] == nil {
		return errors.New("bindings require a registered, unscoped step")
	}
	return nil
}

func (s *execution) enqueue(commands []Command) error {
	w := s.pool
	if w.session == nil {
		id := s.run.ID
		if local := s.run.local; local != nil {
			if id == "" {
				id = strconv.FormatUint(local.next.Add(1), 10)
			}
			if err := s.run.Scheduler.Begin(id, scheduler.Policy{}); err != nil {
				return err
			}
			s.localID = id
		}
		session, err := s.run.Scheduler.Open(w.ctx, id, w.run.Parallelism)
		if err != nil {
			return err
		}
		w.session, w.grants = session, session.Wake()
		if s.run.Resume {
			// A durable wait or restart replaces the scheduler registration.
			// Replaying a ready command alone does not prove execution.
			for i := range s.trace.Nodes {
				if s.trace.Nodes[i].CompletedAttempts != 0 {
					session.MarkStarted()
					break
				}
			}
		}
		w.offers = make(chan proposal)
		s.pending = make(map[ID]Command)
	}
	requests := make([]scheduler.Request, len(commands))
	for i, cmd := range commands {
		n := &s.trace.Nodes[cmd.ID-1]
		req := scheduler.Request{Invocation: int(cmd.ID), Attempt: n.Attempts, Step: n.Name, Handler: n.target(), QueuedAt: n.QueuedAt}
		req.Preemptions = n.Preemptions
		if s.run.Locality != nil {
			req.InputDigest = s.run.Locality(req.Handler, cmd.Input)
		}
		if cmd.Options != nil {
			req.Options = *cmd.Options
		}
		// A recovered ready command or retry did not pass through live
		// validation on this host. Never let a runner confer extra grants.
		if len(req.Options.Bindings) != 0 && (s.run.Resume || cmd.attempt > 1) {
			if err := s.checkBindings(req.Handler, req.Options.Bindings); err != nil {
				return fmt.Errorf("invocation %d: %w", cmd.ID, err)
			}
		}
		if s.run.ContainerOnly || req.Options.Environment != nil {
			grants := s.run.grants()
			if err := grants.CheckGrants(req.Handler, req.Options.Environment); err != nil {
				return fmt.Errorf("invocation %d: %w", cmd.ID, err)
			}
		}
		if s.run.local != nil && !s.run.local.FitsValidated(req.Handler, &req.Options) {
			return fmt.Errorf("invocation %d: local agent cannot satisfy scheduling requirements or resources", cmd.ID)
		}
		if scope := s.run.active[n.Parent]; scope != nil && scope.busy == n.ID {
			req.Affinity = scope.affinity
		}
		requests[i] = req
		s.pending[cmd.ID] = cmd
	}
	return w.session.Submit(requests)
}

func (s *execution) propose(ctx context.Context) error {
	w := s.pool
	leases, err := w.session.Take()
	if err != nil {
		return s.reject(ctx, err)
	}
	var local []proposal
	var requeue []Command
	for _, l := range leases {
		id := ID(l.Invocation)
		n := &s.trace.Nodes[id-1]
		deadline := n.Options.QueueDeadline(n.QueuedAt)
		if deadline != 0 && deadline <= time.Now().UnixMicro() {
			l.Release()
			continue
		}
		if !l.Current() {
			l.Release()
			requeue = append(requeue, s.pending[id])
			continue
		}
		if l.Agent == "local" {
			local = append(local, proposal{Reservation: Reservation{Start: s.run.handler(n)}, lease: l})
			continue
		}
		cmd := s.pending[id]
		a := Assignment{Run: s.run.ID, Agent: l.Agent, Handler: n.target(), Invocation: id, Attempt: n.Attempts, Input: cmd.Input}
		if cmd.Options != nil {
			a.Options = *cmd.Options
			if a.Options.Environment != nil || len(a.Options.Bindings) != 0 {
				a.Options = a.Options.Clone()
			}
		}
		if a.Options.Resources.CPUMillis == 0 {
			a.Options.Resources.CPUMillis = 1000
		}
		if scope := s.run.active[n.Parent]; scope != nil && scope.busy == id {
			a.Scope = n.Parent
			// No workspace may be created until the start is authorized.
		}
		// Network round trips must never block the VM owner, timer heap,
		// unrelated offers or deliveries.
		w.wg.Go(func() {
			p := proposal{lease: l}
			if w.run.Offer == nil {
				p.err = errors.New("remote execution is not configured")
			} else {
				ctx := w.ctx
				if deadline != 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithDeadline(ctx, time.UnixMicro(deadline))
					defer cancel()
				}
				p.Reservation, p.err = w.run.Offer(ctx, a)
			}
			select {
			case w.offers <- p:
			case <-w.ctx.Done():
				p.release()
			}
		})
	}
	if len(requeue) != 0 {
		if err := s.enqueue(requeue); err != nil {
			for _, p := range local {
				p.release()
			}
			return s.reject(ctx, err)
		}
	}
	return s.authorize(ctx, local)
}

func (s *execution) pin(scope *Scope, id ID, l *scheduler.Lease) {
	scope.affinity = l.Pin()
	if scope.agent != "" {
		return
	}
	scope.agent = l.Agent
	closeLocal := scope.Close
	closeRemote, runID := s.run.CloseRemoteScope, s.run.ID
	scope.Close = func() error {
		defer scope.affinity.Release()
		if scope.agent != "local" && closeRemote != nil {
			return errors.Join(closeRemote(scope.agent, runID, id), closeLocal())
		}
		return closeLocal()
	}
}

// Batch grants that are available together, never wait for the slowest
// acceptance. Until Append succeeds every reservation is still revocable.
func (s *execution) authorize(ctx context.Context, batch []proposal) error {
	if len(batch) == 0 {
		return nil
	}
	defer func() {
		for _, p := range batch {
			p.release()
		}
	}()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var retry []Command
	valid := batch[:0]
	at := s.timestamp()
	for _, p := range batch {
		id := ID(p.lease.Invocation)
		n := &s.trace.Nodes[id-1]
		if until := n.Options.QueueDeadline(n.QueuedAt); n.Status != Ready || until != 0 && until <= at {
			p.release()
		} else if !p.lease.Current() || errors.Is(p.err, ErrOfferLost) {
			retry = append(retry, s.pending[id])
			p.release()
		} else {
			valid = append(valid, p)
		}
	}
	batch = valid
	if len(retry) > 0 {
		if err := s.enqueue(retry); err != nil {
			return s.reject(ctx, err)
		}
	}
	if len(batch) == 0 {
		return nil
	}
	e := Event{Kind: Authorized, At: at, Authorizations: make([]Authorization, len(batch))}
	for i, p := range batch {
		id := ID(p.lease.Invocation)
		if p.err == nil && p.Start == nil {
			p.err = errors.New("missing executor")
		}
		if p.err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			err := fmt.Errorf("offer invocation %d to %q: %w", id, p.lease.Agent, p.err)
			return s.reject(ctx, err)
		}
		p.lease.Accepted()
		node := &s.trace.Nodes[id-1]
		e.Authorizations[i] = Authorization{id, node.Attempts, p.lease.Agent}
		if node.Options != nil && s.store != nil {
			for _, request := range node.Options.Bindings {
				e.BindingUses = append(e.BindingUses, request.Scope())
			}
		}
	}
	if err := s.commit(ctx, e); err != nil {
		if errors.Is(err, ErrCanceled) || errors.Is(err, scheduler.ErrAccess) {
			// SQLite declined the fence; only prior grants need outcomes.
			for _, a := range e.Authorizations {
				n := &s.trace.Nodes[a.Invocation-1]
				n.Status, n.Agent, n.AuthorizedAt = Ready, "", 0
				s.trace.queued++
			}
			if errors.Is(err, scheduler.ErrAccess) {
				return s.reject(ctx, err)
			}
			return s.cancelClaim(ctx, err)
		}
		return err
	}
	w := s.pool
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ready = slices.Grow(w.ready, len(batch))
	for _, p := range batch {
		id := ID(p.lease.Invocation)
		n := &s.trace.Nodes[id-1]
		if scope := s.run.active[n.Parent]; scope != nil && scope.busy == id {
			s.pin(scope, n.Parent, p.lease)
		}
		if p.Committed != nil && s.store != nil {
			if s.committed == nil {
				s.committed = make(map[ID]func())
			}
			s.committed[id] = p.Committed
		}
		p.lease.Authorized()
		w.ready = append(w.ready, job{
			Command: s.pending[id], name: n.Name, handler: p.Start,
			release: p.release, lease: p.lease, deadline: n.AttemptDeadline(),
		})
		delete(s.pending, id)
	}
	w.start(len(batch))
	batch = nil // ownership transferred to the workers
	return nil
}
