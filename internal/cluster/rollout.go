package cluster

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"nebula/internal/fleet"
	"nebula/internal/release"
)

// Only the latest rollout is needed. A batch hold and its cursor change in
// one fenced transaction. Between batches, "ready" means the previous batch
// was released but no new agent has been taken out of service yet.
type rolloutRecord struct {
	fleet.Rollout
	Cohort map[string]string `json:"cohort"` // ID -> initial scheduling fingerprint
}

func (l *Ledger) rollout(ctx context.Context) (*rolloutRecord, error) {
	var data []byte
	err := l.readers.QueryRowContext(ctx, `SELECT data FROM fleet_rollout WHERE id=1`).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var record rolloutRecord
	if err := json.Unmarshal(data, &record); err != nil || record.Plan.Target == nil ||
		record.Index < 0 || record.Index >= len(record.Plan.Batches) || record.Revision <= 0 {
		return nil, errors.New("invalid stored rollout")
	}
	return &record, nil
}

func (r *rolloutRecord) active() bool {
	return r != nil && r.Phase != "complete" && r.Phase != "aborted"
}

// Maintenance readiness is live, not a durable permission to reboot. It can
// change on connection loss or failover without a new operator revision.
func (r *rolloutRecord) refresh(agents []fleet.Agent) {
	if !r.active() {
		return
	}
	r.Blockers = nil
	available := 0
	byID := make(map[string]*fleet.Agent, len(agents))
	for i := range agents {
		a := &agents[i]
		byID[a.ID] = a
		if fp, ok := r.Cohort[a.ID]; ok && a.Fingerprint == fp && a.State == "available" {
			available++
		}
	}
	ids := r.Plan.Batches[r.Index].IDs
	target := r.Plan.Target
	block := func(reason string) { r.Blockers = append(r.Blockers, reason) }
	enter := r.Phase == "ready"
	if enter {
		if n := available - len(ids); n < r.Plan.MinAvailable {
			block(fmt.Sprintf("batch would leave %d available; need %d", max(0, n), r.Plan.MinAvailable))
		}
	} else {
		r.Phase = "maintenance"
	}
	for _, id := range ids {
		a := byID[id]
		switch {
		case a == nil || !a.Connected || !a.Healthy:
			block(id + ": waiting for a healthy connection")
		case a.Fingerprint != r.Cohort[id]:
			block(id + ": scheduling configuration changed; restore it or abort and replan")
		case enter:
			if a.State != "available" {
				block(id + ": " + a.State)
			}
			continue
		case !a.Maintenance || a.State != "maintenance" || a.Quarantined || a.ManualDrain:
			block(id + ": waiting for maintenance; inspect agent blockers")
		default:
			if !a.Matches(*target) {
				block(fmt.Sprintf("%s: install %s and reconnect (currently %s, protocol %d)", id, target.Version, a.Version, a.Protocol))
			}
			continue
		}
		if !enter {
			r.Phase = "entering"
		}
	}
}

func (h *Hub) FleetView(ctx context.Context) (fleet.View, error) {
	h.actions.RLock()
	defer h.actions.RUnlock()
	r, err := h.Ledger.rollout(ctx)
	if err != nil {
		return fleet.View{}, err
	}
	agents, err := h.Fleet(ctx)
	v := fleet.View{Current: release.Current(), Agents: agents}
	if err == nil && r != nil {
		r.refresh(agents)
		v.Rollout = &r.Rollout
	}
	return v, err
}

func (h *Hub) saveRollout(ctx context.Context, r *rolloutRecord, before *rolloutRecord) error {
	r.Revision++
	r.Blockers = nil
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	write := func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO fleet_rollout(id,data) VALUES(1,?)
			ON CONFLICT(id) DO UPDATE SET data=excluded.data`, data)
		return err
	}
	if before == nil { // abort never releases a hold
		_, err = h.Ledger.db.ExecContext(ctx, `UPDATE fleet_rollout SET data=? WHERE id=1`, data)
		return err
	}
	action := "exit"
	if before.Phase == "ready" {
		action = "enter"
	}
	return h.fleetAction(ctx, action, before.Plan.Batches[before.Index].IDs, before, write)
}

// ChangeRollout serializes with all operator holds. Start receives
// a server-built plan. Subsequent requests identify a particular revision;
// retrying a request after a lost response cannot skip a canary.
func (h *Hub) ChangeRollout(ctx context.Context, cmd fleet.Command, plan fleet.Plan, selected []fleet.Agent) (*fleet.Rollout, error) {
	h.actions.Lock()
	defer h.actions.Unlock()
	r, err := h.Ledger.rollout(ctx)
	if err != nil {
		return nil, err
	}
	if cmd.Action == "start" {
		if r.active() {
			return nil, errors.New("an upgrade is already in progress")
		}
		if len(plan.Blockers) > 0 {
			return nil, errors.New(strings.Join(plan.Blockers, "; "))
		}
		if plan.Kind != "upgrade" || !plan.Compatible || plan.Target == nil || len(plan.Batches) == 0 {
			return nil, errors.New("expected a compatible upgrade with at least one batch")
		}
		var rev int64
		if r != nil {
			rev = r.Revision
		}
		r = &rolloutRecord{Rollout: fleet.Rollout{Plan: plan, Started: time.Now().UnixMicro(), Phase: "ready", Revision: rev}, Cohort: make(map[string]string)}
		for _, a := range selected {
			if a.ID != "local" {
				r.Cohort[a.ID] = a.Fingerprint
			}
		}
	} else {
		if !r.active() || cmd.Revision != r.Revision {
			return nil, errors.New("no active upgrade at this revision; refresh upgrade status")
		}
		switch cmd.Action {
		case "abort":
			r.Phase = "aborted"
			return &r.Rollout, h.saveRollout(ctx, r, nil)
		case "advance":
		default:
			return nil, errors.New("expected start, advance or abort")
		}
	}
	if r.Plan.Current != release.Current() {
		return nil, errors.New("coordinator release changed; abort and replan")
	}
	agents, err := h.Fleet(ctx)
	if err != nil {
		return nil, err
	}
	r.refresh(agents)
	if len(r.Blockers) > 0 {
		return nil, errors.New(strings.Join(r.Blockers, "; "))
	}
	if r.Phase == "maintenance" {
		before := *r
		if r.Index+1 == len(r.Plan.Batches) {
			r.Phase = "complete"
		} else {
			r.Index++
			r.Phase = "ready"
		}
		if err := h.saveRollout(ctx, r, &before); err != nil {
			return nil, err
		}
		if r.Phase == "complete" {
			return &r.Rollout, nil
		}
		// Verify the previous batch actually returned to service before
		// checking capacity for the next. A restart can resume right here.
		agents, err = h.Fleet(ctx)
		if err != nil {
			return nil, err
		}
		r.refresh(agents)
		if len(r.Blockers) > 0 {
			return &r.Rollout, nil
		}
	}
	before := *r
	r.Phase = "entering"
	if err := h.saveRollout(ctx, r, &before); err != nil {
		return nil, err
	}
	agents, err = h.Fleet(ctx)
	if err != nil {
		return nil, err
	}
	r.refresh(agents)
	return &r.Rollout, nil
}
