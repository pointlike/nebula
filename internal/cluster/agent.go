package cluster

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"nebula/internal/artifact"
	"nebula/internal/binding"
	"nebula/internal/engine"
	"nebula/internal/environment"
	"nebula/internal/extension"
	"nebula/internal/local"
	"nebula/internal/release"
	"nebula/internal/resource"
	"nebula/internal/scheduler"
)

type Agent struct {
	Server, Key, Dir string
	Info             scheduler.Agent
	Extensions       []extension.Descriptor // immutable installed bundles
	Store            *artifact.Store
	Steps            engine.Registry
	Workspace        func() *engine.Scope
	Logs             io.Writer
	Client           *http.Client

	mu      sync.Mutex
	conn    *link
	session string
	epoch   int64
	expiry  *time.Timer
	jobs    map[string]*task
	scopes  map[scopeKey]*workspace
	wg      sync.WaitGroup
	samples sampler
	health  healthMonitor
}

type scopeKey struct {
	run   string
	scope engine.ID
}
type workspace struct {
	*engine.Scope
	env *environment.Spec
}
type task struct {
	offer     frame
	cancel    context.CancelCauseFunc
	done      chan struct{}
	unspooled bool
}

var errEpochStore = errors.New("cannot persist coordinator epoch")

func (j *task) running() bool {
	if j.done == nil {
		return false
	}
	select {
	case <-j.done:
		return false
	default:
		return true
	}
}

func (a *Agent) Run(ctx context.Context) error {
	if err := release.Current().Validate(); err != nil {
		return err
	}
	if err := extension.ValidateDescriptors(a.Extensions); err != nil {
		return err
	}
	if err := binding.ValidateCapabilities(a.Info.Bindings); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(a.Dir, "receipts"), 0700); err != nil {
		return err
	}
	if data, err := os.ReadFile(filepath.Join(a.Dir, "epoch")); err == nil {
		a.epoch, err = strconv.ParseInt(string(data), 10, 64)
		if err != nil || a.epoch <= 0 {
			return errors.New("invalid agent epoch")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	a.session = token()
	a.jobs = make(map[string]*task)
	a.scopes = make(map[scopeKey]*workspace)
	defer a.clear()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	a.health.start(ctx, a.Dir, certExpiry(a.client()))
	go a.samples.run(ctx, a.sendUsage)
	var disconnected time.Time
	backoff := 200 * time.Millisecond
	for ctx.Err() == nil {
		hdr := http.Header{}
		hdr.Set("Authorization", "Bearer "+a.Key)
		hdr.Set(agentHeader, a.Info.ID)
		dial, cancel := context.WithTimeout(ctx, heartbeat)
		ws, resp, err := websocket.Dial(dial, a.Server+"/api/agent", &websocket.DialOptions{HTTPClient: a.client(), HTTPHeader: hdr})
		cancel()
		if err == nil {
			connected := false
			err = a.sessionLoop(ctx, ws, &connected)
			if errors.Is(err, errEpochStore) || errors.Is(err, errProtocol) {
				return err
			}
			if connected {
				backoff = 200 * time.Millisecond
				disconnected = time.Now()
				if a.epoch > 0 {
					a.expireDisconnected()
				}
			}
		} else if resp != nil && (resp.StatusCode/100 == 3 || resp.StatusCode == 401 || resp.StatusCode == 403) {
			return fmt.Errorf("agent enrollment: %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
		}
		if ctx.Err() != nil {
			break
		}
		if !disconnected.IsZero() && time.Since(disconnected) >= lease/2 {
			a.clear()
			a.session = token()
			disconnected = time.Time{}
		}
		fmt.Fprintf(a.Logs, "agent disconnected: %v; reconnecting\n", err)
		select {
		case <-time.After(backoff + time.Duration(rand.Int64N(int64(backoff/4)))):
		case <-ctx.Done():
			return nil
		}
		backoff = min(3*time.Second, 2*backoff)
	}
	return nil
}

// A stalled dial or registration must not extend disconnected execution.
// The timer is disarmed only by a welcome from an eligible leader.
func (a *Agent) expireDisconnected() {
	a.mu.Lock()
	defer a.mu.Unlock()
	var timer *time.Timer
	timer = time.AfterFunc(lease/2, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if timer == a.expiry {
			a.cancelJobs()
		}
	})
	a.expiry = timer
}

func (a *Agent) cancelJobs() {
	if a.expiry != nil {
		a.expiry.Stop()
		a.expiry = nil
	}
	for _, j := range a.jobs {
		if j.cancel != nil {
			j.cancel(nil)
		}
	}
}

// A brief transport outage is not an execution cancellation. A lost session
// does end all processes and invalidates every mutable workspace.
func (a *Agent) clear() {
	a.mu.Lock()
	a.cancelJobs()
	a.mu.Unlock()
	a.wg.Wait()
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, s := range a.scopes {
		s.Close()
	}
	clear(a.scopes)
	clear(a.jobs)
}

// A new leader names the exact live tasks it has adopted. A mutable scope
// is never transferred. Close old scopes after their owners have stopped,
// before the new registration can admit work. Receipts survive independently.
func (a *Agent) retain(tokens []string) {
	keep := make(map[string]bool, len(tokens))
	for _, id := range tokens {
		keep[id] = true
	}
	a.mu.Lock()
	var stopped []<-chan struct{}
	for id, j := range a.jobs {
		if j.offer.Scope == 0 && keep[id] {
			continue
		}
		if j.running() {
			j.cancel(nil)
			stopped = append(stopped, j.done)
		}
	}
	a.mu.Unlock()
	for _, done := range stopped {
		<-done
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, j := range a.jobs {
		if !j.running() && !j.unspooled {
			delete(a.jobs, id)
		}
	}
	for _, s := range a.scopes {
		s.Close()
	}
	clear(a.scopes)
}

func (a *Agent) sessionLoop(ctx context.Context, ws *websocket.Conn, connected *bool) error {
	l := connect(ctx, ws, 0, nil)
	defer l.stop()
	a.mu.Lock()
	var active []string
	var activeExtension bool
	for token, j := range a.jobs {
		if j.running() {
			active = append(active, token)
			activeExtension = activeExtension || j.offer.ExtensionDigest != ""
		}
	}
	a.mu.Unlock()
	info := a.Info
	build := release.Current()
	l.send(frame{Type: "register", Version: build.MinProtocol, Build: &build, Epoch: a.epoch, Agent: &info,
		Extensions: a.Extensions, Session: a.session, Tokens: active})
	welcome, err := l.read()
	if err != nil {
		if invalidFrame(err) {
			return fmt.Errorf("%w: malformed coordinator registration response", errProtocol)
		}
		return err
	}
	if welcome.Type == "heartbeat" {
		return errors.New("coordinator registration timed out")
	}
	// A stale coordinator cannot end the grace period for live adoption,
	// even by sending a terminal protocol rejection.
	if welcome.Epoch < a.epoch || welcome.Resume && welcome.Epoch != a.epoch {
		return errors.New("registration rejected: stale or inconsistent coordinator epoch")
	}
	if err := checkWelcome(build, welcome); err != nil {
		return err
	}
	if activeExtension && welcome.Version < 6 {
		// Do not extend a live extension lease through a legacy coordinator.
		// Keep the normal disconnected grace period and receipt replay.
		return errors.New("live extensions require agent protocol v6")
	}
	if !a.compatibleBindings(welcome) {
		return errors.New("incompatible coordinator binding grants")
	}
	if welcome.Epoch > a.epoch {
		if err := spool(filepath.Join(a.Dir, "epoch"), []byte(strconv.FormatInt(welcome.Epoch, 10))); err != nil {
			return fmt.Errorf("%w: %v", errEpochStore, err)
		}
		a.epoch = welcome.Epoch
	}
	a.Info.Pool = welcome.Pool
	if !welcome.Resume && a.epoch > 0 {
		a.retain(welcome.Tokens)
	} else if !welcome.Resume {
		// A replacement coordinator has no live reservation for old tasks.
		// Finish those before advertising free capacity; never reuse their scopes.
		timer := time.AfterFunc(lease/2, func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			for _, id := range active {
				if j := a.jobs[id]; j != nil && j.cancel != nil {
					j.cancel(nil)
				}
			}
		})
		a.wg.Wait()
		timer.Stop()
		a.clear()
	}
	// With no running tasks (including on startup), nothing can spool
	// between this scan and publishing the link. On a live reconnect keep
	// counting completions and defer the replay scan until after publication.
	var entries []os.DirEntry
	if len(active) == 0 {
		entries, err = a.receiptFiles()
		if err != nil {
			return err
		}
		a.health.receipts.Store(int64(len(entries)))
	}
	ready := frame{Type: "ready", Epoch: a.epoch}
	if welcome.Version >= 6 {
		h := a.health.report()
		ready.Health = &h
		l.health.Store(&a.health)
	}
	if !l.send(ready) {
		return errors.New("agent registration interrupted")
	}
	*connected = true
	a.mu.Lock()
	if a.expiry != nil {
		a.expiry.Stop()
		a.expiry = nil
	}
	a.conn = l
	for id, j := range a.jobs {
		if j.unspooled {
			l.send(frame{Type: "completed", Token: id})
		}
	}
	a.mu.Unlock()
	fmt.Fprintf(a.Logs, "Agent %s connected to %s\n", a.Info.ID, a.Server)
	defer func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.conn = nil
		for id, j := range a.jobs {
			if j.cancel == nil {
				delete(a.jobs, id)
			}
		}
	}()
	// Re-send completed outcomes, never launch them again.
	if len(active) != 0 {
		entries, err = a.receiptFiles()
		if err != nil {
			return err
		}
	}
	for _, entry := range entries {
		b, err := os.ReadFile(a.path(entry.Name()))
		if os.IsNotExist(err) {
			continue
		}
		var m frame
		if err != nil || len(b) >= maxFrame || json.Unmarshal(b, &m) != nil || m.Token != entry.Name() || m.Type != "completed" {
			// A corrupt receipt is evidence of a protocol failure. Silently
			// skipping it could turn it into a lost outcome at lease expiry.
			m = frame{Type: "completed", Token: entry.Name()}
		}
		select {
		case l.control <- m:
		case <-l.ctx.Done():
			return l.ctx.Err()
		}
	}
	for {
		m, err := l.read()
		if err != nil {
			return err
		}
		if m.Epoch != a.epoch {
			return errors.New("coordinator epoch changed on an established connection")
		}
		if m.Type == "heartbeat" {
			continue
		}
		if !validToken(m.Token) {
			return errors.New("invalid execution token")
		}
		a.mu.Lock()
		j := a.jobs[m.Token]
		switch m.Type {
		case "offer":
			if j != nil || ready.Health != nil && !a.health.report().Ready ||
				welcome.Version < 6 && m.ExtensionDigest != "" || !welcome.BindingPins.covers(m.BindingPins) || !a.accept(m) {
				l.send(frame{Type: "rejected", Token: m.Token})
			} else {
				a.jobs[m.Token] = &task{offer: m}
				l.send(frame{Type: "accepted", Token: m.Token})
			}
		case "start":
			if j != nil && j.cancel == nil {
				a.start(ctx, j, &m)
			} else if j == nil {
				l.send(frame{Type: "lost", Token: m.Token})
			}
		case "probe":
			if j == nil {
				l.send(frame{Type: "lost", Token: m.Token})
			}
		case "cancel":
			if j != nil && j.cancel != nil {
				if m.TimedOut {
					j.cancel(engine.ErrAttemptTimeout)
				} else {
					j.cancel(nil)
				}
			} else {
				delete(a.jobs, m.Token)
			}
		case "ack":
			if j == nil || !j.running() {
				delete(a.jobs, m.Token)
				if err := os.Remove(a.path(m.Token)); err == nil {
					a.health.receipts.Add(-1)
				} else if !os.IsNotExist(err) {
					a.health.spoolFailed()
				}
			}
		case "close":
			key := scopeKey{m.Run, m.Scope}
			var pending []<-chan struct{}
			for _, job := range a.jobs {
				if job.done != nil && job.offer.Run == key.run && job.offer.Scope == key.scope {
					pending = append(pending, job.done)
				}
			}
			a.mu.Unlock()
			// A lost cancellation reply is not proof the workspace is idle.
			// Cleanup may itself be slow; keep reading control frames.
			a.wg.Go(func() {
				for _, done := range pending {
					<-done
				}
				a.mu.Lock()
				s := a.scopes[key]
				delete(a.scopes, key)
				a.mu.Unlock()
				var msg string
				if s != nil {
					if err := s.Close(); err != nil {
						msg = err.Error()
					}
				}
				l.send(frame{Type: "closed", Token: m.Token, Error: msg})
			})
			continue
		}
		a.mu.Unlock()
	}
}

func validToken(id string) bool        { _, err := hex.DecodeString(id); return len(id) == 40 && err == nil }
func (a *Agent) path(id string) string { return filepath.Join(a.Dir, "receipts", id) }

func (a *Agent) receiptFiles() ([]os.DirEntry, error) {
	entries, err := os.ReadDir(filepath.Join(a.Dir, "receipts"))
	return slices.DeleteFunc(entries, func(e os.DirEntry) bool { return !validToken(e.Name()) }), err
}

func (a *Agent) accept(m frame) bool {
	if len(m.Input) != 0 || m.Agent != nil || len(m.Extensions) != 0 || m.Run != "" && m.Invocation <= 0 {
		return false
	}
	if extensionHandler(m.Handler) {
		d := descriptorFor(a.Extensions, m.Handler)
		if d == nil || m.ExtensionDigest == "" || m.ExtensionDigest != d.Digest || m.Run == "" {
			return false
		}
	} else if m.ExtensionDigest != "" {
		return false
	}
	// Check only the offered subset for feasibility. Independently derive
	// its exact pins from the immutable local installation before accepting.
	info := a.Info
	info.Bindings = m.BindingPins
	if m.Options == nil || !info.Fits(m.Handler, *m.Options) || m.Options.Resources.CPUMillis <= 0 {
		return false
	}
	if len(m.Options.Bindings) != 0 || len(m.BindingPins) != 0 {
		pins, ok := bindingPins(a.Info.Bindings, m.Options.Bindings)
		if !ok || !slices.Equal(pins, m.BindingPins) || m.Run == "" || m.Scope != 0 {
			return false
		}
	}
	scoped := m.Handler == "workspace.exec" || m.Handler == "workspace.snapshot"
	if scoped != (m.Scope != 0) || scoped && a.Workspace == nil || !scoped && a.Steps[m.Handler] == nil {
		return false
	}
	if scoped {
		// A later offer cannot change the execution contract of an
		// already materialized workspace, even after reconnecting.
		if s := a.scopes[scopeKey{m.Run, m.Scope}]; s != nil {
			env := m.Options.Environment
			if (env == nil) != (s.env == nil) || env != nil && !env.Equal(*s.env) {
				return false
			}
		}
	}
	// Validate local capacity as a final guard against stale advertisements.
	used := m.Options.Resources
	n := 1
	for _, j := range a.jobs {
		if j.done != nil {
			select {
			case <-j.done:
				continue
			default:
			}
		}
		n++
		if scoped && m.Run == j.offer.Run && m.Scope == j.offer.Scope {
			return false
		}
		r := j.offer.Options.Resources
		used.CPUMillis += r.CPUMillis
		used.Memory += r.Memory
		used.Disk += r.Disk
	}
	cap := a.Info.Capacity
	return (a.Info.MaxConcurrent == 0 || n <= a.Info.MaxConcurrent) && used.CPUMillis <= cap.CPUMillis &&
		(cap.Memory == 0 || used.Memory <= cap.Memory) && (cap.Disk == 0 || used.Disk <= cap.Disk)
}

type stream struct {
	agent       *Agent
	token, name string
	remaining   int
}

func (s *stream) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 && s.remaining > 0 {
		size := min(len(p), 16<<10, s.remaining)
		s.agent.mu.Lock()
		if l := s.agent.conn; l != nil {
			logs := l.logs
			if len(l.control) < 4 {
				logs = l.control
			}
			select {
			case logs <- frame{Type: "log", Token: s.token, Stream: s.name, Text: string(p[:size])}:
			default:
			}
		}
		s.agent.mu.Unlock()
		s.remaining -= size
		p = p[size:]
	}
	return n, nil
}

// start runs under a.mu, so the task has a cancel function and a deadline
// before the session can receive a cancellation or lose its connection.
func (a *Agent) start(ctx context.Context, j *task, m *frame) {
	ctx, j.cancel = context.WithCancelCause(ctx)
	if parent := m.TraceParent; len(parent) == 55 && !strings.ContainsRune(parent, 0) {
		ctx = local.WithTraceParent(ctx, func(context.Context) string { return parent })
	}
	j.done = make(chan struct{})
	input := m.Input
	// Keep enforcing this authorization during disconnect and
	// adoption, without assuming synchronized wall clocks.
	var stop context.CancelFunc
	if ms := j.offer.Options.TimeoutMs; ms > 0 {
		remaining := m.TimeoutUs
		if remaining <= 0 || remaining > ms*1000 {
			remaining = ms * 1000
		}
		ctx, stop = engine.WithAttemptDeadline(ctx, time.Now().Add(time.Duration(remaining)*time.Microsecond))
	}
	a.wg.Go(func() {
		defer j.cancel(nil)
		if stop != nil {
			defer stop()
		}
		a.execute(ctx, j, input)
	})
}

func (a *Agent) execute(ctx context.Context, job *task, input json.RawMessage) {
	m := job.offer
	m.Input = input
	result, err := a.invoke(ctx, m)

	o := outcome{Usage: result.Usage}
	if result.Cache != nil && result.Cache.Status == "bypass" {
		o.CacheBypass = result.Cache.Reason
	}
	switch {
	case errors.Is(err, engine.ErrIndeterminate), errors.Is(err, engine.ErrConflict), errors.Is(err, engine.ErrDiverged):
		// No valid result to forward; never flatten this into a retryable
		// handler error or report the execution token as lost.
	case m.Options.TimeoutMs > 0 && engine.AttemptErr(ctx) == engine.ErrAttemptTimeout:
		o.Error, o.Canceled, o.TimedOut = engine.ErrAttemptTimeout.Error(), true, true
	case err == nil:
		o.Output = result.Output
	case engine.IsInvalidResult(err):
		// A pinned handler can report a definitive failure after effects.
		// Do not flatten it into a retryable process error.
		if m.ExtensionDigest != "" || len(m.BindingPins) != 0 {
			o.Error, o.InvalidResult = err.Error(), true
		}
	default:
		o.Error = err.Error()
		// A late cancellation does not prove that the command stopped.
		// In particular, output publication can fail after a successful exit.
		o.Invalid = engine.IsInvalidInput(err)
		o.Canceled = !o.Invalid && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, engine.ErrCanceled))
		var exit interface{ ExitCode() int }
		if errors.As(err, &exit) {
			code := exit.ExitCode()
			o.Code = &code
		}
	}
	receipt := frame{Type: "completed", Token: m.Token, Outcome: &o}
	data, err := json.Marshal(receipt)
	if o.Usage != nil && len(data) >= maxFrame {
		// wsjson writes a trailing newline. Optional measurements must
		// never push a previously valid receipt over the wire limit.
		o.Usage = nil
		data, err = json.Marshal(receipt)
	}
	if err != nil || len(data) >= maxFrame {
		// Preserve the protocol failure, not an unsendable frame.
		receipt.Outcome = nil
		data, err = json.Marshal(receipt)
	}
	if err == nil {
		err = spool(a.path(m.Token), data)
	}
	if err != nil {
		// A failed rename can include the execution token in its destination.
		a.health.spoolFailed()
		fmt.Fprintf(a.Logs, "cannot preserve completion: %s\n", strings.ReplaceAll(err.Error(), m.Token, "[redacted]"))
		// Storage failure is not proof of a lost execution. Report the
		// unusable receipt even if the session has to reconnect first.
		receipt.Outcome = nil
	} else {
		a.health.receipts.Add(1)
	}
	a.mu.Lock()
	job.unspooled = err != nil
	close(job.done)
	l := a.conn
	a.mu.Unlock()
	if l != nil {
		l.send(receipt)
	}
}

func spool(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".receipt-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (a *Agent) invoke(ctx context.Context, m frame) (engine.Result, error) {
	if err := ctx.Err(); err != nil {
		return engine.Result{}, err
	}
	handler := a.Steps[m.Handler]
	first := true
	if m.Scope != 0 {
		key := scopeKey{m.Run, m.Scope}
		a.mu.Lock()
		s := a.scopes[key]
		first = s == nil
		if s == nil && a.Workspace != nil {
			s = &workspace{Scope: a.Workspace(), env: m.Options.Environment}
			a.scopes[key] = s
		}
		a.mu.Unlock()
		if s != nil {
			handler = s.Steps[m.Handler]
		}
	}
	if handler == nil {
		return engine.Result{}, engine.InvalidInput(errors.New("handler unavailable"))
	}
	build := usesArchives(m.Handler)
	var transferUs int64
	if build && first {
		var input treeInput
		if err := json.Unmarshal(m.Input, &input); err != nil {
			return engine.Result{}, engine.InvalidInput(err)
		}
		if input.Input != nil {
			start := time.Now()
			err := a.transfer(ctx, m.Token, *input.Input, false)
			transferUs = time.Since(start).Microseconds()
			if err != nil {
				return engine.Result{Usage: &resource.Usage{ArtifactUs: transferUs}}, err
			}
		}
	}
	stdout := &stream{a, m.Token, "stdout", 1 << 20}
	stderr := &stream{a, m.Token, "stderr", 1 << 20}
	ctx = local.WithStreams(ctx, stdout, stderr)
	ctx = engine.WithPlacement(ctx, *m.Options)
	if m.Run != "" {
		ctx = engine.WithInvocation(ctx, m.Run, m.Invocation)
	}
	if m.Handler == "exec" || m.Handler == "workspace.exec" || m.ExtensionDigest != "" {
		ctx = local.WithSampler(ctx, func(_ context.Context, read func() resource.Usage) func() {
			return a.samples.add(&probe{token: m.Token, read: read})
		})
	}
	if m.Handler == "log" {
		var msg string
		if err := json.Unmarshal(m.Input, &msg); err != nil {
			return engine.Result{}, engine.InvalidInput(err)
		}
		fmt.Fprintln(stdout, msg)
		return engine.Result{Output: json.RawMessage("null")}, nil
	}
	if len(m.Options.Bindings) == 0 {
		var stop func()
		ctx, stop = a.samples.withProgress(ctx, m.Token)
		defer stop()
	}
	if m.Options.TimeoutMs > 0 {
		if err := engine.AttemptErr(ctx); err != nil {
			return engine.Result{}, err
		}
	}
	r, err := handler(ctx, m.Input)
	if err == nil && build {
		var ref *artifact.Ref
		if err = json.Unmarshal(r.Output, &ref); err != nil {
			return engine.Result{}, engine.ErrIndeterminate
		}
		if ref != nil {
			start := time.Now()
			err = a.transfer(ctx, m.Token, *ref, true)
			transferUs += time.Since(start).Microseconds()
			if err != nil {
				// The process has already succeeded. An upload failure is
				// never a retryable process failure.
				r.Output = nil
				err = engine.InvalidInput(fmt.Errorf("publish output: %w", err))
			}
		}
	}
	if transferUs > 0 {
		if r.Usage == nil {
			r.Usage = &resource.Usage{}
		}
		r.Usage.ArtifactUs += transferUs
	}
	return r, err
}
