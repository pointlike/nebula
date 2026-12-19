package cluster

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"nebula/internal/fleet"
	"nebula/internal/scheduler"
)

type agentHolds struct {
	manual, maintenance, quarantine bool
}

// All paths which lift a hard gate, including reconnection and release of
// the last adopted attempt, must respect the other reasons for isolation.
// Maintenance is a separate scheduler gate: it admits pinned work only.
func (h *Hub) gate(id string) scheduler.Gate {
	g, p := h.holds[id], h.peers[id]
	hard := g.manual || g.quarantine
	if p != nil {
		a := h.records[id]
		if h.Registration != nil {
			_, disabled := h.Registration(id)
			hard = hard || disabled
		}
		hard = hard || p.retiring || !p.ready || p.adopted > 0 || len(p.draining) > 0 ||
			p.conn.ctx.Err() != nil || !a.Healthy || healthProblem(a, time.Now().UnixMicro()) != ""
	}
	return scheduler.Gate{ID: id, Hard: hard, Maintenance: g.maintenance}
}

func (h *Hub) applyGate(id string) {
	h.Scheduler.ApplyGates([]scheduler.Gate{h.gate(id)})
}

// A grant can predate an operator hold. Reject new offers in that gap,
// without interfering with close, receipt replay, or already-started work.
func (h *Hub) blocked(p *peer, m frame) bool {
	g := h.holds[p.id]
	if g.manual || g.quarantine || g.maintenance && h.owners[scopeKey{m.Run, m.Scope}] != p {
		return true
	}
	if p.ready || h.Registration != nil {
		// A busy socket can keep carrying logs after health reports stop.
		if gate := h.gate(p.id); gate.Hard {
			h.Scheduler.ApplyGates([]scheduler.Gate{gate})
			return true
		}
	}
	return false
}

// Called under h.mu or during startup. Offline agents have no scheduler
// registration; their gates are installed on the next ready handshake.
func (h *Hub) setHold(id, kind string, on bool) {
	g := h.holds[id]
	switch kind {
	case "agent":
		g.manual = on
	case "maintenance":
		g.maintenance = on
	case "quarantine":
		g.quarantine = on
	}
	if g == (agentHolds{}) {
		delete(h.holds, id)
	} else {
		h.holds[id] = g
	}
}

// FleetAction commits the entire selection or none of it. Operator writes
// serialize separately from socket traffic and scheduler reservations.
func (h *Hub) FleetAction(ctx context.Context, action string, ids []string) error {
	h.actions.Lock()
	defer h.actions.Unlock()
	if action == "exit" {
		r, err := h.Ledger.rollout(ctx)
		if err != nil {
			return err
		}
		if r.active() && r.Phase != "ready" {
			batch := r.Plan.Batches[r.Index].IDs // sorted at planning time
			for _, id := range ids {
				if _, held := slices.BinarySearch(batch, id); held {
					return errors.New("agent belongs to an active upgrade; advance or abort it first")
				}
			}
		}
	}
	return h.fleetAction(ctx, action, ids, nil, nil)
}

// Caller holds actions. A rollout supplies both its preconditions and the
// cursor write that must commit with this batch.
func (h *Hub) fleetAction(ctx context.Context, action string, ids []string, before *rolloutRecord, extra func(*sql.Tx) error) error {
	var kind string
	switch action {
	case "drain", "undrain":
		kind = "agent"
	case "enter", "exit":
		kind = "maintenance"
	case "quarantine", "release":
		kind = "quarantine"
	default:
		return errors.New("unknown fleet action")
	}
	if len(ids) == 0 {
		return errors.New("empty fleet selection")
	}
	on := action == "drain" || action == "enter" || action == "quarantine"
	verify := action == "exit" || action == "release"
	check := func(agents []fleet.Agent) error {
		targets, err := (fleet.Selector{IDs: ids}).Select(agents)
		if err != nil {
			return err
		}
		for _, a := range targets {
			if verify && len(a.Blockers) != 0 {
				return fmt.Errorf("cannot %s agent %q: %s", action, a.ID, strings.Join(a.Blockers, ", "))
			}
		}
		return nil
	}
	if before == nil {
		agents, err := h.Fleet(ctx)
		if err != nil {
			return err
		}
		if err := check(agents); err != nil {
			return err
		}
	}
	tx, err := h.Ledger.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Bound statement size and round trips on both SQLite and PostgreSQL.
	for start := 0; start < len(ids); start += 1000 {
		batch := ids[start:min(start+1000, len(ids))]
		args := make([]any, 1, len(batch)+1)
		args[0] = kind
		for _, id := range batch {
			args = append(args, id)
		}
		q := "DELETE FROM holds WHERE kind=? AND name IN (?" + strings.Repeat(",?", len(batch)-1) + ")"
		if on {
			q = "INSERT INTO holds(kind,name) VALUES(?1,?)" + strings.Repeat(",(?1,?)", len(batch)-1) + " ON CONFLICT(kind,name) DO NOTHING"
		}
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return err
		}
	}
	if extra != nil {
		if err := extra(tx); err != nil {
			return err
		}
	}
	// Acquire the peer lock only after waiting for the writer and staging
	// all rows. No reconnect can replace a verified registration between
	// the final check, commit and publication of scheduler gates.
	h.mu.Lock()
	defer h.mu.Unlock()
	if before != nil {
		before.refresh(h.fleetLocked())
		if len(before.Blockers) != 0 {
			return errors.New(strings.Join(before.Blockers, "; "))
		}
	} else if verify {
		if err := check(h.fleetLocked()); err != nil {
			return err
		}
	}
	if !h.current() {
		return errors.New("coordinator unavailable")
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	gates := make([]scheduler.Gate, len(ids))
	for i, id := range ids {
		h.setHold(id, kind, on)
		gates[i] = h.gate(id)
	}
	h.Scheduler.ApplyGates(gates)
	return nil
}
