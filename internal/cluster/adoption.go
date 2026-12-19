package cluster

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"nebula/internal/binding"
	"nebula/internal/engine"
	"nebula/internal/postgres"
)

// Transfer just this authorization to the new connection generation. Renewing
// the old generation instead would also revive absent and unrelated attempts.
// Retrieve the original grant under the same write fence and expiry check.
func (l *Ledger) adopt(ctx context.Context, id, generation string, m *missing, now time.Time) (archiveGrant, error) {
	var grant archiveGrant
	clock, deadline := `?8`, `?2`
	expiry := now.Add(lease).UnixMicro()
	if postgres.IsDB(l.db) {
		clock, deadline = pgNow, pgNow+`+?2`
		expiry = lease.Microseconds()
	}
	err := l.db.QueryRowContext(ctx, `UPDATE leases SET generation=?1, expires=`+deadline+`
		WHERE token=?3 AND agent=?4 AND run=?5 AND invocation=?6 AND attempt=?7 AND expires>=0
		AND (expires>`+clock+` OR EXISTS (SELECT 1 FROM renewals r WHERE r.generation=leases.generation AND r.expires>`+clock+`))
		RETURNING input_digest,upload`,
		generation, expiry, id, m.agent, m.run, m.invocation, m.attempt, now.UnixMicro()).Scan(&grant.input, &grant.upload)
	return grant, err
}

// Only a startup binding AND possession of its opaque token on the
// authenticated agent connection can authorize continuation. Never offer,
// start, or recreate a mutable workspace here.
func (h *Hub) adopt(ctx context.Context, p *peer, active []string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, heartbeat)
	defer cancel()
	var keep []string
	seen := make(map[string]bool)
	for _, id := range active {
		if !validToken(id) || seen[id] {
			continue
		}
		seen[id] = true
		h.mu.Lock()
		m := h.missing[id]
		if m == nil || m.agent != p.id || m.received || m.faulted {
			h.mu.Unlock()
			continue
		}
		digest, granted := p.grants[m.handler]
		if !time.Now().Before(m.expires) || m.handler == "workspace.exec" || m.handler == "workspace.snapshot" ||
			!granted || !binding.Matches(p.bindings, m.bindings) {
			// A live claim we cannot retain isn't proof of absence.
			m.faulted = true
			h.mu.Unlock()
			continue
		}
		if o := p.pending[id]; o != nil {
			// A previous welcome may have been lost before ready.
			if o.recovery == m && !o.stopping {
				keep = append(keep, id)
			}
			h.mu.Unlock()
			continue
		}
		expires := m.expires
		h.mu.Unlock()
		now := time.Now()
		write, stop := context.WithDeadline(ctx, expires)
		grant, err := h.Ledger.adopt(write, id, p.generation, m, now)
		stop()
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		h.mu.Lock()
		if err != nil || !time.Now().Before(m.expires) {
			m.faulted = true
		} else if h.current() && h.missing[id] == m {
			m.expires = now.Add(lease)
			o := &offer{started: true, recovery: m}
			if m.handler == "exec" {
				o.archives = grant
			}
			if m.handler == "exec" || digest != "" {
				o.live = &LiveUsage{Agent: p.id, Run: m.run, Invocation: int(m.invocation), Attempt: m.attempt}
			}
			p.pending[id] = o
			p.adopted++
			m.expiry = time.AfterFunc(o.nextExpiry(), func() { h.expireAdoption(p, id, o) })
			keep = append(keep, id)
		}
		h.mu.Unlock()
	}
	return keep, nil
}

func (o *offer) nextExpiry() time.Duration {
	m := o.recovery
	left := time.Until(m.expires)
	if !o.stopping && !o.timedOut && m.deadline != 0 {
		left = min(left, time.Until(time.UnixMicro(m.deadline)))
	}
	return left
}

// Recovery may not have reached this sibling yet. Enforce the last committed
// deadline independently of its waiter (including archive and permit access).
func (h *Hub) expireAdoption(p *peer, id string, o *offer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p.pending[id] != o {
		return
	}
	m := o.recovery
	if time.Now().Before(m.expires) {
		if !o.stopping && m.deadline != 0 && time.Now().UnixMicro() >= m.deadline {
			// Cancellation requests termination. Keep the permit and wait
			// for a definitive receipt or the existing lease expiry.
			o.timedOut = true
			h.stopAdoption(id, m)
		}
		m.expiry.Reset(o.nextExpiry())
		return
	}
	if p.conn != nil {
		// Expiring while still attached isn't proof of loss. Force a new
		// handshake before any more work can reach this agent.
		m.faulted = true
		p.ready = false
		p.conn.stop()
	}
	h.releaseAdoption(p, id)
}

// Keep the normal one-write-per-busy-peer heartbeat cost. Never advance an
// in-memory deadline before the generation renewal has committed.
func (h *Hub) renew(ctx context.Context, p *peer) error {
	h.mu.Lock()
	busy, adopted := len(p.pending) != 0, p.adopted > 0
	now := time.Now()
	if adopted {
		busy = false
		for _, o := range p.pending {
			if m := o.recovery; m != nil && !now.Before(m.expires) {
				h.mu.Unlock()
				return engine.ErrIndeterminate
			}
			busy = busy || !o.stopping
		}
	}
	h.mu.Unlock()
	if !busy {
		return nil
	}
	if !h.current() {
		return engine.ErrIndeterminate
	}
	if h.Epoch > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, heartbeat)
		defer cancel()
	}
	err := h.Ledger.renew(ctx, p.generation)
	if err != nil || !adopted {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, o := range p.pending {
		if m := o.recovery; m != nil && !o.stopping && time.Now().Before(m.expires) {
			m.expires = now.Add(lease)
		}
	}
	return nil
}

// Called with h.mu held. Release the capacity fence on actual completion,
// even if the replay owner is still waiting for a different invocation.
// The permit and receipt stay with Reconcile, and ACK still needs a commit.
func (h *Hub) receiveMissing(p *peer, f frame, o *offer) bool {
	adopted := o != nil && o.recovery != nil
	if f.Type != "completed" && !(adopted && f.Type == "lost") {
		return false
	}
	if adopted {
		h.releaseAdoption(p, f.Token)
	}
	m := h.missing[f.Token]
	if m == nil || m.agent != p.id {
		return adopted
	}
	if !time.Now().Before(m.expires) {
		if h.Epoch > 0 {
			m.faulted = true
		}
		return true
	}
	if !m.received {
		m.received = true
		// Delivery can acquire the lock before a due timer. Only apply the
		// clock to a live adoption, never to an already spooled receipt.
		m.timedOut = adopted && (o.timedOut || !o.stopping && m.deadline != 0 && time.Now().UnixMicro() >= m.deadline)
		m.result <- f.completion()
	}
	return true
}

func (h *Hub) releaseAdoption(p *peer, id string) {
	m := p.pending[id].recovery
	m.expiry.Stop()
	m.expiry = nil
	if m.release != nil && (h.missing[id] != m || !time.Now().Before(m.expires)) {
		m.release()
	}
	delete(p.pending, id)
	p.adopted--
	if p.adopted == 0 && p.ready {
		h.applyGate(p.id)
	}
}

// Abandoning replay revokes archive access immediately. Keep the agent
// drained until it confirms termination or its connection expires.
func (h *Hub) stopAdoption(id string, m *missing) bool {
	p := h.peers[m.agent]
	if p == nil || !h.current() {
		return false
	}
	o := p.pending[id]
	if o == nil || o.recovery != m || o.stopping {
		return false
	}
	o.stopping = true
	o.archives = archiveGrant{}
	if p.ready {
		p.conn.send(frame{Type: "cancel", Token: id, TimedOut: o.timedOut})
	}
	return true
}
