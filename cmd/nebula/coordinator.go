package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"nebula/internal/access"
	"nebula/internal/admin"
	"nebula/internal/artifact"
	"nebula/internal/catalog"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/forecast"
	"nebula/internal/history"
	"nebula/internal/local"
	"nebula/internal/maintenance"
	"nebula/internal/orchestration"
	"nebula/internal/runs"
	"nebula/internal/scheduler"
)

// All admission is bounded, including runs blocked on an exclusive group.
// Queueing for a run gate reserves no agent capacity or execution permits.
type coordinator struct {
	bindings      bindingCatalog
	certExpires   int64
	tokenAuth     bool
	artifacts     string
	objects       *artifact.Store
	term          *leaderTerm
	obs           *observation
	ctx           context.Context
	store         *history.Store
	ledger        *cluster.Ledger
	profile       engine.Run
	hub           *cluster.Hub
	scheduler     *scheduler.Scheduler
	forecasts     *forecast.Service
	timeout       time.Duration
	logs          io.Writer
	cfg           serverConfig
	adminState    atomic.Pointer[admin.State]
	registrations atomic.Pointer[agentRegistry]
	mu            sync.Mutex
	live          map[string]*running
	inspecting    int                   // bounded pre-admission discovery for older submitters
	attached      map[string]chan reply // HTTP clients awaiting a root result across child-only suspensions
	groups        map[string][]*running
	admitting     []*running        // submissions whose root policy is still unknown
	restarts      []cluster.Pending // accepted before this coordinator started
	drained       chan struct{}     // non-nil after admission closes
	wg            sync.WaitGroup
	wake          chan struct{}
}

type running struct {
	deadline   int64
	progress   *runs.LiveProgress
	who        access.Run
	simulation *history.SimulationAdmission
	resume     bool
	ID         string `json:"id"`
	Queue      string `json:"queue"`
	Priority   string `json:"priority"`
	Group      string `json:"group,omitempty"`
	Status     string `json:"status"`
	cancel     context.CancelFunc
	open       chan struct{}
	turn       chan struct{}
	link       string
}

type reply struct {
	out json.RawMessage
	err error
}

// Only the coordinator writes this envelope. Keep the snapshot at top level
// so older submissions and child admission can still read just the program.
type inboxProgram struct {
	orchestration.Snapshot
	Rerun      *engine.Rerun     `json:"rerun,omitempty"`
	Diagnostic *engine.RunPolicy `json:"diagnostic,omitempty"`
}

type admission struct {
	caller     access.Principal
	link       string
	fresh      bool
	attach     bool
	resume     bool
	startup    bool
	ownsPermit bool // only for startup reconciliation
	version    int
	launch     *catalog.Launch
	rerun      *engine.Rerun
	diagnostic *engine.RunPolicy
	startData  []byte
	parent     string
	program    *orchestration.Program // already verified by child, rerun or legacy submission planning
}

var errCapacity = errors.New("active run admission limit reached")

// Keep the agent connections alive while admitted turns finish or suspend.
// Timers, unadmitted children and submissions stay in SQLite for restart.
func (c *coordinator) drain(grace time.Duration) {
	c.mu.Lock()
	c.drained = make(chan struct{})
	n := len(c.live)
	c.mu.Unlock()
	if n == 0 || grace == 0 {
		return
	}
	fmt.Fprintf(c.logs, "Draining %d active runs for up to %s\n", n, grace)
	select {
	case <-c.drained:
	case <-time.After(grace):
		fmt.Fprintln(c.logs, "Shutdown grace expired; stopping active attempts")
	}
}

// Admission is serialized only while reserving a run ID. SQLite is the durable
// submission inbox; its identity survives a suspension and wake-up.
func (c *coordinator) launch(id string, s orchestration.Snapshot, a admission) (<-chan reply, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.launchLocked(id, s, a)
}

func (c *coordinator) launchLocked(id string, s orchestration.Snapshot, a admission) (<-chan reply, error) {
	if (a.rerun != nil && a.rerun.Only) != (a.diagnostic != nil) {
		return nil, errors.New("invalid diagnostic policy")
	}
	if id == "" || len(id) > 256 || s.Timeout < 0 || s.Timeout == 0 && !a.fresh || s.Jobs < 0 || s.Jobs > orchestration.MaxJobs || !json.Valid([]byte(s.Input)) {
		return nil, errors.New("invalid submission")
	}
	if s.ChildDepth < 0 || s.ChildDepth > engine.MaxChildDepth || engine.IsChildID(id) != (s.ChildDepth > 0) ||
		a.fresh && (a.parent != "") != (s.ChildDepth > 0) {
		return nil, errors.New("child runs can only be started by their parent")
	}
	if c.ctx.Err() != nil {
		return nil, c.ctx.Err()
	}
	if c.drained != nil || c.term != nil && !c.term.valid() {
		return nil, engine.ErrShutdown
	}
	if c.live[id] != nil {
		return nil, engine.ErrConflict
	}
	full := c.runSlotsLocked() == 0 && !(a.startup && a.ownsPermit)
	if full || len(c.restarts) != 0 && !a.startup {
		// Internal wakeups, children and trigger deliveries stay queued.
		if c.obs != nil && c.obs.simulation != nil && a.fresh && a.parent == "" && (a.launch == nil || a.launch.Delivery == nil) {
			c.obs.simulation.reject()
		}
		return nil, errCapacity
	}
	p, release := c.ledger.Access.Fence()
	defer release()
	who, err := c.executionIdentity(id, p, a)
	if err != nil {
		return nil, err
	}
	// Only new admissions see management changes. Restarts and durable
	// wakes already carry the exact settings saved with their submission.
	var config catalog.Configuration
	if a.fresh {
		s, config = c.resolveAdmission(s, a, who, p)
		if config.Blocked != "" {
			return nil, fmt.Errorf("%w: %s", catalog.ErrForbidden, config.Blocked)
		}
		config.Run = id
	}
	policy := scheduler.Policy{Queue: s.Queue, Priority: s.Priority}
	scope := c.agentScope(p, who)
	if err := c.scheduler.BeginScoped(id, policy, scope); err != nil {
		return nil, err
	}
	if a.fresh {
		data, err := json.Marshal(inboxProgram{Snapshot: s, Rerun: a.rerun, Diagnostic: a.diagnostic})
		if err == nil {
			err = c.ledger.Admit(c.ctx, cluster.Admission{
				ID: id, Profile: c.profile.ResumeKey, Data: data, Priority: s.Priority, Parent: a.parent,
				Launch: a.launch, Who: who, Rerun: a.rerun, Configuration: &config,
			})
			if a.launch == nil && a.parent == "" {
				a.startData = data
			}
		}
		if err != nil {
			c.scheduler.End(id)
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(c.ctx, min(c.timeout, s.Timeout))
	r := &running{ID: id, who: who, resume: a.resume, Queue: s.Queue, Priority: s.Priority, Status: "running", open: make(chan struct{}), cancel: cancel}
	if deadline, ok := ctx.Deadline(); ok {
		r.deadline = deadline.UnixMicro()
	}
	if c.obs != nil && c.obs.simulation != nil && a.fresh {
		r.simulation = c.obs.simulation.admit(id, policy, s.Jobs, scope)
	}
	if len(a.link) == 55 {
		r.link = a.link
	}
	r.turn = make(chan struct{})
	if len(c.admitting) == 0 {
		close(r.turn)
	}
	c.admitting = append(c.admitting, r)
	c.live[id] = r
	var done chan reply
	if a.attach {
		done = make(chan reply, 1)
		if c.attached == nil {
			c.attached = make(map[string]chan reply)
		}
		c.attached[id] = done
	}
	c.wg.Go(func() {
		defer cancel()
		res := c.execute(ctx, r, s, a)
		if a.resume && a.version == 0 {
			c.hub.EndRecovery(id)
		}
		c.finish(ctx, r, res)
	})
	return done, nil
}

// Manual recovery reuses the saved coordinator submission verbatim. Only
// startup can reconcile an outstanding authorization with agent receipts.
func (c *coordinator) resumeInterrupted(ctx context.Context, id string, version int) error {
	detail, err := (runs.Service{Store: c.store}).Inspect(ctx, id, false)
	if err != nil {
		return err
	}
	if detail.Status != "interrupted" || detail.Version != version {
		return engine.ErrConflict
	}
	for _, n := range detail.Nodes {
		// Local authorizations may use the original step's repeat budget.
		// An outstanding remote lease needs the startup receipt handshake.
		remote := n.Agent != "" && n.Agent != "local"
		if n.Status != engine.Dispatched || !remote && n.CanRepeat() {
			continue
		}
		if c.obs != nil {
			c.obs.RecoveryRefusals.Add(1)
		}
		if remote {
			return fmt.Errorf("%s (attempt %d on %q): %w; remote receipts are reconciled on coordinator startup", n.Name, n.Attempts, n.Agent, engine.ErrIndeterminate)
		}
		return fmt.Errorf("%s (attempt %d): %w", n.Name, n.Attempts, engine.ErrIndeterminate)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.live[id] != nil {
		return engine.ErrConflict
	}
	item, err := c.ledger.Interrupted(ctx, c.profile.ResumeKey, id, version)
	if err != nil {
		return err
	}
	var program inboxProgram
	if err := json.Unmarshal(item.Data, &program); err != nil {
		return err
	}
	program.Priority = item.Priority
	_, err = c.launchLocked(id, program.Snapshot, admission{resume: true, rerun: program.Rerun, diagnostic: program.Diagnostic})
	return err
}

// Compilation is parallel. Only group admission must observe submission
// order, so a slow older bundle cannot supersede a newer one. Release the
// next entrant before waiting for a group slot. The caller holds c.mu.
func (c *coordinator) admitted(r *running) {
	if r.turn == nil {
		return
	}
	r.turn = nil
	i := slices.Index(c.admitting, r)
	c.admitting = slices.Delete(c.admitting, i, i+1)
	if i == 0 && len(c.admitting) > 0 {
		close(c.admitting[0].turn)
	}
}

// Catalog launches and explicit submission overrides already retain their
// queue and priority. A group is input-dependent; without one, the queue
// timeout only affects steps and is already recorded on each command.
func needsRunPolicy(s orchestration.Snapshot, p engine.RunPolicy) bool {
	return p.Group != "" ||
		s.Queue == "" && p.Queue != "" && p.Queue != "default" ||
		s.Priority == "" && p.Priority != "" && p.Priority != "normal"
}

func (c *coordinator) policy(ctx context.Context, r *running, opts engine.RunPolicy) (err error) {
	if r.turn == nil {
		return errors.New("root policy already set")
	}
	if opts.Group != "" {
		if opts.QueueTimeoutMs > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeoutCause(ctx, time.Duration(opts.QueueTimeoutMs)*time.Millisecond, engine.ErrGroupTimeout)
			defer cancel()
			defer func() {
				if err != nil && context.Cause(ctx) == engine.ErrGroupTimeout {
					err = engine.ErrGroupTimeout
				}
			}()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.turn:
		}
	}
	c.mu.Lock()
	c.admitted(r)
	if ctx.Err() != nil {
		c.mu.Unlock()
		return ctx.Err()
	}
	if r.Queue == "" {
		r.Queue = opts.Queue
	}
	if r.Priority == "" {
		r.Priority = opts.Priority
	}
	// The root's policy runs before the first ready request. A nested
	// pipeline cannot change scheduling policy for an existing run.
	policy := scheduler.Policy{Queue: r.Queue, Priority: r.Priority}
	if err := c.scheduler.Configure(r.ID, policy); err != nil {
		c.mu.Unlock()
		return err
	}
	if r.simulation != nil {
		r.simulation.Policy = policy
		c.obs.simulation.offer(*r.simulation)
		r.simulation = nil
	}
	if opts.Group == "" {
		c.mu.Unlock()
		return nil
	}
	queue := c.groups[opts.Group]
	// A continuation is not a newer submission. Replaying a group decision
	// must neither reject this run nor supersede a newer member. A child
	// can also reach the gate just before its own ancestor releases it.
	if r.resume {
		opts.Policy = "queue"
	} else if len(queue) != 0 && engine.IsChildID(r.ID) && opts.Policy != "" && opts.Policy != "queue" {
		ancestors, err := c.store.Ancestors(ctx, r.ID)
		if err != nil {
			c.mu.Unlock()
			return err
		}
		if slices.ContainsFunc(queue, func(queued *running) bool { return slices.Contains(ancestors, queued.ID) }) {
			opts.Policy = "queue"
		}
	}
	switch opts.Policy {
	case "", "queue":
	case "reject":
		if len(queue) > 0 {
			c.mu.Unlock()
			return fmt.Errorf("run group %q is busy", opts.Group)
		}
	case "latest", "cancel-previous":
		if len(queue) > 0 {
			if err := c.supersede(r.who, queue, opts.Policy == "cancel-previous"); err != nil {
				c.mu.Unlock()
				return err
			}
			queue = queue[:1]
		}
	default:
		c.mu.Unlock()
		return errors.New("invalid run concurrency policy")
	}
	r.Group = opts.Group
	c.groups[r.Group] = append(queue, r)
	if len(queue) == 0 {
		c.mu.Unlock()
		return nil
	}
	r.Status = "queued"
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-r.open:
		return ctx.Err()
	}
}

func (c *coordinator) finish(ctx context.Context, r *running, result reply) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	result.err = c.finishLocked(ctx, r, result.err)
	// Deliver the final reply before a drain cancels the HTTP context.
	c.respondLocked(r.ID, result)
	if c.drained != nil && len(c.live) == 0 {
		close(c.drained)
	}
	return result.err
}

func (c *coordinator) finishLocked(ctx context.Context, r *running, err error) error {
	defer c.ledger.Catalog.Triggers.Wake()
	if r.simulation != nil { // launch failed before root defaults were available
		c.obs.simulation.offer(*r.simulation)
	}
	c.admitted(r) // failed compilation, initialization or cancellation
	c.scheduler.End(r.ID)
	// With excess live runs, only the transition from full to available
	// opens an admission slot.
	if len(c.live) == c.management().Config.Settings.MaxRuns || engine.IsChildID(r.ID) {
		c.notifyWake()
	}
	delete(c.live, r.ID)
	if r.Group != "" {
		q := c.groups[r.Group]
		for i, node := range q {
			if node != r {
				continue
			}
			q = append(q[:i], q[i+1:]...)
			if len(q) == 0 {
				delete(c.groups, r.Group)
			} else {
				c.groups[r.Group] = q
				if i == 0 {
					q[0].Status = "running"
					close(q[0].open)
				}
			}
			break
		}
	}
	// A cancellation can win while a waking run is still queued for its
	// group, before replay claims the timer, or just as the VM suspends.
	// Serialize the final check with operator actions and supersession.
	var waiting *engine.WaitingError
	if r.resume && errors.Is(err, engine.ErrGroupTimeout) && c.ctx.Err() == nil {
		// A durable wake can expire before replay claims the timer. Close
		// that prefix so the next sweep cannot keep retrying the same wake.
		err = c.cancelPending(r.ID, engine.ErrGroupTimeout)
	} else if ctx.Err() != nil && c.ctx.Err() == nil &&
		(errors.Is(err, ctx.Err()) || errors.Is(err, engine.ErrIndeterminate) || errors.As(err, &waiting)) {
		err = c.cancelPending(r.ID, ctx.Err())
	}
	c.logRun(r.ID, err)
	// Keep the submission through suspension: a crash can follow a timer
	// or signal claim before its next ready attempt gets a chance to run.
	if errors.As(err, &waiting) {
		c.notifyWake()
		return err
	}
	if err == nil {
		return c.ledger.Forget(c.ctx, r.ID)
	} else if errors.Is(err, engine.ErrCanceled) {
		return c.failLaunch(r.ID, err)
	} else if c.ctx.Err() == nil {
		events, e := c.store.InspectEvents(c.ctx, r.ID, false)
		if e == nil && len(events) == 0 {
			return c.failLaunch(r.ID, err)
		}
		if e == nil && (events[len(events)-1].Kind == engine.Finished || events[len(events)-1].Kind == engine.Canceled) {
			return errors.Join(err, c.ledger.Forget(c.ctx, r.ID))
		}
	}
	return err
}

func (c *coordinator) cancelPending(id string, cause error) error {
	events, err := c.store.InspectEvents(c.ctx, id, false)
	if err != nil {
		return err
	}
	if len(events) == 0 || events[len(events)-1].Kind == engine.Canceled {
		return errors.Join(engine.ErrCanceled, cause)
	}
	if events[len(events)-1].Kind == engine.Finished {
		return cause
	}
	kind := engine.Canceled
	if errors.Is(cause, context.DeadlineExceeded) {
		kind = "timeout"
	} else if errors.Is(cause, engine.ErrGroupTimeout) {
		kind = "queue-timeout"
	}
	stop := engine.Event{Kind: engine.Canceled, At: time.Now().UnixMicro(), Failure: cause.Error(), Issue: &engine.Failure{Kind: kind}}
	trace, err := engine.Inspect(events)
	if err != nil {
		return fmt.Errorf("%w: %v", engine.ErrIndeterminate, err)
	}
	// Cancellation during startup can interrupt a receipt check. Record
	// uncertainty, not a confirmed agent cancellation. Leaving an open
	// authorization here could repeat it on the next coordinator restart.
	for i := range trace.Nodes {
		n := &trace.Nodes[i]
		if n.Status == engine.Dispatched {
			stop.Results = append(stop.Results, engine.Result{
				Invocation: n.ID, Attempt: n.Attempts, Failure: &engine.Failure{Kind: "indeterminate"},
				Error: "recovery stopped before the outcome was known",
			})
		}
	}
	var store engine.History = c.store
	if c.obs != nil {
		store = &observedHistory{History: store, o: c.obs, start: trace.StartedAt}
	}
	if err := store.Append(c.ctx, id, len(events), stop); err != nil {
		return err
	}
	return errors.Join(engine.ErrCanceled, cause)
}

func (c *coordinator) execute(ctx context.Context, r *running, s orchestration.Snapshot, a admission) reply {
	if c.artifacts != "" {
		release, err := maintenance.AcquireStore(c.artifacts)
		if err != nil {
			return reply{err: err}
		}
		defer release()
	}
	p := a.program
	if p == nil {
		var err error
		p, err = c.compile(s)
		if err != nil {
			return reply{err: err}
		}
	}
	run := c.profile
	run.ID, run.Resume, run.ExpectedVersion = r.ID, a.resume, a.version
	run.Rerun = a.rerun
	// Published revisions and their validated parameters outlive the inbox.
	// A one-off root instead keeps its private snapshot with Started.
	if !a.resume && s.ChildDepth == 0 && r.who.Scope == "" {
		run.StartData = a.startData
	}
	run.ChildDepth = s.ChildDepth
	run.Children = func(ctx context.Context, _ []engine.ChildRequest) ([]engine.Result, error) {
		return c.store.ChildResults(ctx, r.ID)
	}
	run.Parallelism, run.Private = s.Jobs, !s.Previews
	run.Scheduler = c.scheduler
	run.Offer = c.hub.Offer
	run.Reconcile = c.hub.Reconcile
	run.CloseRemoteScope = c.hub.CloseScope
	run.ResumeData = func() ([]byte, error) {
		c.mu.Lock()
		s.Priority, s.Queue = r.Priority, r.Queue
		c.mu.Unlock()
		return json.Marshal(inboxProgram{Snapshot: s, Rerun: a.rerun, Diagnostic: a.diagnostic})
	}
	service := runs.Service{Store: c.store}
	exec, flush, progress := service.RecordLive(ctx, &run)
	c.mu.Lock()
	r.progress = progress
	c.mu.Unlock()
	run.History = &authorizedHistory{History: run.History, c: c, who: r.who}
	var h *observedHistory
	if c.obs != nil {
		h = &observedHistory{History: run.History, o: c.obs}
		h.segment.Link = r.link
		run.History = h
		if c.obs.propagate {
			exec = local.WithTraceParent(exec, h.traceParent)
		}
	}
	// A diagnostic has no VM turn to discover root policy. Its private
	// launch and wake checkpoints carry the source's resolved selector.
	if a.diagnostic != nil {
		if err := c.policy(exec, r, *a.diagnostic); err != nil {
			return reply{err: errors.Join(err, flush())}
		}
	} else {
		run.ApplyPolicy = func(policy engine.RunPolicy) error {
			if err := c.policy(exec, r, policy); err != nil {
				return err
			}
			// A crash can occur between Started and the first dispatch.
			// A waiting prefix, in contrast, has already passed this gate.
			if s.ChildDepth == 0 && a.version == 0 && needsRunPolicy(s, policy) {
				return c.ledger.RecordPolicy(exec, r.ID, policy)
			}
			return nil
		}
	}
	out, err := p.Execute(exec, json.RawMessage(s.Input), run)
	if a.resume && h != nil {
		h.finishReplay(time.Now(), err)
	}
	return reply{out, errors.Join(err, flush())}
}

func (c *coordinator) change(ctx context.Context, op change) error {
	switch op.Action {
	case "preempt":
		return c.scheduler.Preempt(op.ID)
	case "priority":
		c.mu.Lock()
		defer c.mu.Unlock()
		r := c.live[op.ID]
		if r == nil {
			return runs.ErrNotFound
		}
		if err := c.scheduler.SetPriority(op.ID, op.Value); err != nil {
			return err
		}
		r.Priority = op.Value
		return c.ledger.Priority(ctx, op.ID, op.Value)
	case "drain", "undrain":
		return c.hub.FleetAction(ctx, op.Action, []string{op.ID})
	case "pause", "unpause":
		pause := op.Action == "pause"
		c.mu.Lock()
		defer c.mu.Unlock()
		if err := c.scheduler.Pause(op.ID, pause); err != nil {
			return err
		}
		return c.ledger.Hold(ctx, "queue", op.ID, pause)
	case "cancel":
		c.mu.Lock()
		if r := c.live[op.ID]; r != nil {
			r.cancel()
			c.mu.Unlock()
			return nil
		}
		c.mu.Unlock()
		ok, err := (runs.Service{Store: c.store}).Cancel(ctx, op.ID)
		if err == nil && !ok {
			return runs.ErrNotFound
		}
		return err
	default:
		return errors.New("unknown scheduling action")
	}
}

func (c *coordinator) recover() error {
	saved, err := c.ledger.Saved(c.ctx, c.profile.ResumeKey)
	if err != nil {
		return err
	}
	// Rebuild pending permits across the entire inbox before any writer
	// can admit a new attempt on the embedded agent.
	pending := saved[:0]
	for _, item := range saved {
		if item.Kind == engine.Waiting {
			continue
		}
		if item.Kind == engine.Canceled || item.Kind == engine.Finished {
			if err := c.ledger.Forget(c.ctx, item.ID); err != nil {
				return err
			}
			continue
		}
		if item.Kind != "" {
			events, err := c.store.InspectEvents(c.ctx, item.ID, false)
			if err != nil {
				return err
			}
			trace, err := engine.Inspect(events)
			if err != nil {
				return err
			}
			if err := c.hub.Expect(c.ctx, item.ID, trace); err != nil {
				return err
			}
		}
		pending = append(pending, item)
	}
	if len(pending) == 0 {
		return nil
	}
	// Never queue a restored permit behind work that might require it.
	// A persisted maxRuns reduction can leave more permit owners than
	// slots. Only those owners may exceed the new limit, and only here.
	owners := c.hub.PermitOwners()
	if len(owners) != 0 {
		slices.SortStableFunc(pending, func(a, b cluster.Pending) int {
			if owners[a.ID] == owners[b.ID] {
				return 0
			}
			if owners[a.ID] {
				return -1
			}
			return 1
		})
	}
	c.restarts = pending
	return c.recoverAvailable(owners)
}

// Only startup and then the wake loop refill this queue. Unadmitted work
// remains durable across another restart and consumes no VM or worker.
func (c *coordinator) recoverAvailable(owners map[string]bool) error {
	for len(c.restarts) != 0 {
		next := c.restarts[0]
		item, err := c.ledger.Submission(c.ctx, c.profile.ResumeKey, next.ID)
		if err != nil {
			return err
		}
		var s inboxProgram
		if err := json.Unmarshal(item.Data, &s); err != nil {
			return err
		}
		s.Priority = item.Priority
		a := admission{resume: next.Kind != "", startup: true, ownsPermit: owners[next.ID], rerun: s.Rerun, diagnostic: s.Diagnostic}
		if !a.resume {
			a.startData = item.Data
		}
		c.mu.Lock()
		_, err = c.launchLocked(item.ID, s.Snapshot, a)
		if err == nil {
			c.restarts = c.restarts[1:]
			if len(c.restarts) == 0 {
				c.restarts = nil
			}
		}
		full := c.runSlotsLocked() == 0
		moreOwners := len(c.restarts) != 0 && owners[c.restarts[0].ID]
		c.mu.Unlock()
		if errors.Is(err, errCapacity) {
			// A lower ceiling may have landed during the submission read.
			// Leave this entry first in line until a slot opens.
			return nil
		}
		if err != nil || full && !moreOwners {
			return err
		}
	}
	return nil
}

// A hint only: the durable index is also checked after a restart and for
// writers in other processes. Coalesce bursts without blocking producers.
func (c *coordinator) notifyWake() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *coordinator) watch() error {
	// Batch siblings across short bursts of saturation, but give due timers
	// and receipts an admission turn even under a continuous child backlog.
	const batch = 64
	budget := batch
	for c.ctx.Err() == nil {
		c.mu.Lock()
		available := c.runSlotsLocked()
		draining := c.drained != nil
		c.mu.Unlock()
		if draining {
			return nil
		}
		if available == 0 {
			// finish signals when capacity opens. Leave due wakes in place.
			select {
			case <-c.ctx.Done():
				return nil
			case <-c.wake:
				continue
			}
		}
		if len(c.restarts) != 0 {
			if err := c.recoverAvailable(nil); err != nil {
				return err
			}
			continue
		}
		var more bool
		if budget > 0 {
			launched, err := c.launchChildren(min(available, budget))
			if err != nil {
				return err
			}
			budget -= launched
			if launched == available {
				continue
			}
			more = launched > 0
		} else {
			more = true
		}
		budget = batch
		w, err := c.store.NextWake(c.ctx, c.profile.ResumeKey)
		if err != nil {
			return err
		}
		delay := time.Second
		if w.Metadata != nil {
			var s inboxProgram
			err = json.Unmarshal(w.Metadata, &s)
			if err == nil {
				_, err = c.launch(w.ID, s.Snapshot, admission{resume: true, version: w.Version, rerun: s.Rerun, diagnostic: s.Diagnostic})
			}
			if errors.Is(err, errCapacity) {
				continue
			}
			// A resolution deletes this version. Delay stale candidates without
			// blocking an unrelated run behind a slow worker.
			if err == nil || errors.Is(err, engine.ErrConflict) {
				delay = 250 * time.Millisecond
			}
			if err := c.store.Snooze(c.ctx, w, time.Now().Add(delay)); err != nil {
				return err
			}
			continue
		}
		if more {
			continue
		}
		if w.Ready != 0 {
			delay = min(delay, time.Until(time.UnixMicro(w.Ready)))
		}
		select {
		case <-c.ctx.Done():
			return nil
		case <-c.wake:
		case <-time.After(delay):
		}
	}
	return nil
}
