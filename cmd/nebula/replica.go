package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"nebula/internal/postgres"
)

// Keep one public listener across terms. Standbys serve only probes. The
// scheduler, credentials, workers and every DB handle belong to one term.
type replica struct {
	db     *postgres.Cluster
	mu     sync.Mutex
	active *leaderTerm
}

type leaderTerm struct {
	owner   *replica
	lease   *postgres.Lease
	until   atomic.Pointer[time.Time]
	latency atomic.Int64
	c       *coordinator
	handler http.Handler
	stop    func()
}

// A conservative local deadline also stops an old process after a long GC
// pause. It never grants write authority: the DB tests that in each transaction.
func (t *leaderTerm) fresh(start time.Time) {
	until := start.Add(3 * time.Second)
	t.until.Store(&until)
	t.latency.Store(time.Since(start).Microseconds())
}

func (t *leaderTerm) valid() bool {
	until := t.until.Load()
	return until != nil && time.Now().Before(*until)
}

func (p *replica) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/livez" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	p.mu.Lock()
	t := p.active
	if t == nil || !t.valid() {
		p.mu.Unlock()
		w.Header().Set("Retry-After", "1")
		http.Error(w, "coordinator unavailable", http.StatusServiceUnavailable)
		return
	}
	// Removing the active handler fences Add before the coordinator joins.
	t.c.wg.Add(1)
	p.mu.Unlock()
	defer t.c.wg.Done()
	ctx, cancel := context.WithCancel(r.Context())
	// Canceling a context alone does not interrupt a blocked HTTP body
	// read or response write. A slow client must not hold up the next term
	// on this listener. Join the callback before returning the writer.
	done := make(chan struct{})
	stop := context.AfterFunc(t.c.ctx, func() {
		defer close(done)
		cancel()
		rc := http.NewResponseController(w)
		now := time.Now()
		rc.SetReadDeadline(now)
		rc.SetWriteDeadline(now)
	})
	defer func() {
		if !stop() {
			<-done
		}
		cancel()
	}()
	if r.Method == http.MethodGet && r.URL.Path == "/leaderz" {
		t.c.mu.Lock()
		draining := t.c.drained != nil
		t.c.mu.Unlock()
		if draining || !t.valid() || ctx.Err() != nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	t.handler.ServeHTTP(w, r.WithContext(ctx))
}

func serveReplicas(ctx context.Context, options serverOptions, host grants, timeout time.Duration, logs io.Writer) error {
	dsn := os.Getenv("NEBULA_POSTGRES_URL")
	if dsn == "" {
		return errors.New("--postgres requires NEBULA_POSTGRES_URL")
	}
	db, err := postgres.Open(ctx, dsn, options.replica)
	if err != nil {
		return err
	}
	defer db.Close()
	p := &replica{db: db}
	ln, err := net.Listen("tcp", options.listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	s := http.Server{Handler: p, TLSConfig: options.tls, ReadHeaderTimeout: 5 * time.Second}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer s.Close()
	go func() {
		if options.cert != "" {
			cancel(s.ServeTLS(ln, options.cert, options.key))
		} else {
			cancel(s.Serve(ln))
		}
	}()
	scheme := "http"
	if options.cert != "" {
		scheme = "https"
	}
	fmt.Fprintf(logs, "Nebula replica %s: %s://%s\n", options.replica, scheme, ln.Addr())
	var blocked bool
	for ctx.Err() == nil {
		start := time.Now()
		probe, stop := context.WithTimeout(ctx, 2*time.Second)
		lease, err := db.Acquire(probe)
		stop()
		wasBlocked := blocked
		blocked = errors.Is(err, postgres.ErrSweepInterrupted)
		if err != nil {
			if ctx.Err() == nil && !(blocked && wasBlocked) {
				fmt.Fprintln(logs, "coordinator election:", err)
			}
		} else if lease != nil {
			t := &leaderTerm{owner: p, lease: lease}
			t.fresh(start)
			fmt.Fprintf(logs, "Coordinator %s acquired epoch %d\n", options.replica, lease.Epoch)
			options.term = t
			err := t.withLease(ctx, logs, func(active context.Context) error {
				return serveStore(active, options, lease.Path, host, timeout, logs)
			})
			if err != nil && !errors.Is(err, errLeadership) {
				if !postgres.Error(err) {
					return err
				}
				fmt.Fprintln(logs, "coordinator database:", err)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	if errors.Is(context.Cause(ctx), context.Canceled) {
		return nil
	}
	return context.Cause(ctx)
}

var errLeadership = errors.New("coordinator lost leadership")

func (t *leaderTerm) withLease(parent context.Context, logs io.Writer, run func(context.Context) error) error {
	ctx, lose := context.WithCancelCause(parent)
	defer lose(nil)
	// Renew during startup and planned drain, until we withdraw the router.
	renew, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-renew.Done():
				return
			case <-tick.C:
			}
			start := time.Now()
			probe, stop := context.WithTimeout(renew, 1500*time.Millisecond)
			err := t.lease.Renew(probe)
			stop()
			if err != nil || !t.valid() {
				t.until.Store(nil)
				if renew.Err() == nil {
					fmt.Fprintf(logs, "Stepping down from epoch %d\n", t.lease.Epoch)
					lose(errLeadership)
				}
				return
			}
			t.fresh(start)
		}
	}()
	t.stop = sync.OnceFunc(func() {
		cancel()
		<-done
		t.until.Store(nil)
		release, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		if err := t.lease.Release(release); err != nil {
			fmt.Fprintln(logs, "coordinator lease release:", err)
		}
	})
	defer t.stop()
	err := run(ctx)
	if errors.Is(context.Cause(ctx), errLeadership) {
		return errLeadership
	}
	return err
}

// Recovery has restored outstanding permits before this route is published.
// Revoke the writer before interrupting workers so demotion cannot commit
// cancellation of a remote command the next leader can still adopt.
func (t *leaderTerm) serve(parent context.Context, c *coordinator, handler http.Handler, watch <-chan error, grace time.Duration) error {
	t.c, t.handler = c, handler
	p := t.owner
	p.mu.Lock()
	p.active = t
	p.mu.Unlock()
	var err error
	select {
	case <-parent.Done():
		if !errors.Is(context.Cause(parent), errLeadership) && t.valid() {
			c.drain(grace)
		}
	case err = <-watch:
	}
	p.mu.Lock()
	p.active = nil
	p.mu.Unlock()
	t.stop()
	return err
}
