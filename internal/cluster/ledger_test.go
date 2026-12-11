package cluster

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
)

func queueLease(ctx context.Context, l *Ledger, id, generation string, a engine.Assignment) <-chan error {
	done := make(chan error, 1)
	go func() { done <- l.authorize(ctx, id, generation, a) }()
	synctest.Wait()
	return done
}

// Pin the only connection so the first insert is in flight while the others
// queue. No sleeps or assumptions about goroutine scheduling.
func holdLeaseWriter(t *testing.T, l *Ledger) func() {
	t.Helper()
	conn, err := l.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	first := queueLease(t.Context(), l, token(), token(), engine.Assignment{Run: "first", Agent: "a", Invocation: 1})
	return func() {
		conn.Close()
		if err := <-first; err != nil {
			t.Fatal(err)
		}
	}
}

func TestLeaseGroupOwnership(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		l, _ := testLedger(t)
		release := holdLeaseWriter(t, l)
		id, retry, gen := token(), token(), token()
		a := engine.Assignment{Run: "job", Agent: "builder", Invocation: 7}
		one := queueLease(ctx, l, id, gen, a)
		a.Attempt = 2
		two := queueLease(ctx, l, retry, token(), a)
		a.Attempt = 3
		canceled, cancel := context.WithCancel(ctx)
		three := queueLease(canceled, l, token(), gen, a)
		cancel()
		if err := <-three; !errors.Is(err, context.Canceled) {
			t.Fatalf("queued cancellation: %v", err)
		}
		release()
		if err := errors.Join(<-one, <-two); err != nil {
			t.Fatal(err)
		}
		initial := time.Now().Add(lease)
		time.Sleep(time.Second) // Advance the synthetic clock before renewing just one generation.
		if err := l.renew(ctx, gen); err != nil {
			t.Fatal(err)
		}
		n := engine.Node{Invocation: engine.Invocation{ID: a.Invocation}, Agent: a.Agent}
		for i, want := range []struct {
			id      string
			expires time.Time
		}{{id, initial.Add(time.Second)}, {retry, initial}, {}} {
			n.Attempts = i + 1
			got, expires, err := l.lookup(ctx, a.Run, n)
			if err != nil || got != want.id || !expires.Equal(want.expires) {
				t.Fatalf("attempt %d: token %q expiry %s: %v", n.Attempts, got, expires, err)
			}
		}
	})
}

func TestLeaseGroupIsolatesConflicts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		l, _ := testLedger(t)
		id := token()
		a := engine.Assignment{Run: "job", Agent: "builder", Invocation: 1, Attempt: 1}
		if err := l.authorize(ctx, id, token(), a); err != nil {
			t.Fatal(err)
		}
		if err := l.invalidate(ctx, id); err != nil {
			t.Fatal(err)
		}
		release := holdLeaseWriter(t, l)
		first := queueLease(ctx, l, token(), token(), engine.Assignment{Run: "valid", Agent: "worker", Invocation: 1})
		duplicate := queueLease(ctx, l, token(), token(), a)
		a.Run = "other"
		collision := queueLease(ctx, l, id, token(), a)
		last := queueLease(ctx, l, token(), token(), a)
		release()
		if err := errors.Join(<-first, <-last); err != nil {
			t.Fatal(err)
		}
		if <-duplicate == nil || <-collision == nil {
			t.Fatal("duplicate attempt or token authorized")
		}
		n := engine.Node{Invocation: engine.Invocation{ID: a.Invocation}, Agent: a.Agent, Attempts: 1}
		if _, _, err := l.lookup(ctx, "job", n); !errors.Is(err, engine.ErrIndeterminate) {
			t.Fatalf("conflict cleared the original token's fence: %v", err)
		}
	})
}

func TestLeaseGroupCommitFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		l, _ := testLedger(t)
		// Both statements succeed. Only COMMIT fails, so a premature success,
		// separate transactions or a retry after commit failure would leak a start.
		if _, err := l.db.Exec(`PRAGMA foreign_keys=ON;
			CREATE TABLE checks(id TEXT REFERENCES leases(token) DEFERRABLE INITIALLY DEFERRED);
			CREATE TRIGGER reject AFTER INSERT ON leases WHEN NEW.run='bad'
			BEGIN INSERT INTO checks VALUES('missing'); END`); err != nil {
			t.Fatal(err)
		}
		release := holdLeaseWriter(t, l)
		a := engine.Assignment{Run: "good", Agent: "builder", Invocation: 1}
		good := queueLease(ctx, l, token(), token(), a)
		a.Run = "bad"
		bad := queueLease(ctx, l, token(), token(), a)
		release()
		if <-good == nil || <-bad == nil {
			t.Fatal("authorized a start despite a failed shared commit")
		}
		var count int
		if err := l.db.QueryRow("SELECT count(*) FROM leases WHERE run!='first'").Scan(&count); err != nil || count != 0 {
			t.Fatalf("after rollback: %d leases, %v", count, err)
		}
	})
}
