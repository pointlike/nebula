package cluster

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/fleet"
	"nebula/internal/history"
	"nebula/internal/pgtest"
	"nebula/internal/release"
	"nebula/internal/scheduler"
)

func TestUpgradeCapacityAndReceiptFences(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { checkRollout(t, filepath.Join(t.TempDir(), "rollout.db")) })
	t.Run("postgres", func(t *testing.T) { checkRollout(t, pgtest.Path(t)) })
}

func checkRollout(t *testing.T, path string) {
	ctx := t.Context()
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	l, err := OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	h := NewHub(scheduler.New(scheduler.Config{}), l, store)
	current := release.Current()
	target := current
	target.Version = "next"
	for _, id := range []string{"a", "b", "c"} {
		info := scheduler.Agent{ID: id, Pool: "ci", Handlers: []string{"build"}}
		if err := h.Scheduler.Register(info); err != nil {
			t.Fatal(err)
		}
		h.records[id] = &fleet.Agent{AgentState: scheduler.AgentState{Agent: info}, Version: current.Version, Build: &current, Protocol: 6, Connected: true, Healthy: true, LastSeen: time.Now().UnixMicro(), Fingerprint: fingerprint(info)}
		h.peers[id] = &peer{id: id, registered: true, ready: true, conn: &link{ctx: ctx}}
	}
	req := fleet.Request{Kind: "upgrade", Selector: fleet.Selector{Pool: "ci"}, Target: &target, MinAvailable: 2}
	all := inventory(t, h)
	plan, err := fleet.BuildPlan(ctx, all, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := h.ChangeRollout(ctx, fleet.Command{Action: "start", Request: req}, plan, all)
	if err != nil || r.Phase != "maintenance" || r.Index != 0 {
		t.Fatalf("canary: %+v %v", r, err)
	}
	advance := func(rev int64) (*fleet.Rollout, error) {
		t.Helper()
		return h.ChangeRollout(ctx, fleet.Command{Action: "advance", Revision: rev}, fleet.Plan{}, nil)
	}
	first := r.Revision
	a := h.records["a"]
	a.Version = target.Version // label matches but the advertised contract does not
	if _, err := advance(first); err == nil {
		t.Fatal("released without verifying manifest")
	}
	a.Build = nil
	if _, err := advance(first); err == nil {
		t.Fatal("released with only a version label")
	}
	a.Build = &target
	a.Receipts = 1
	if _, err := advance(first); err == nil {
		t.Fatal("released while receipt unacknowledged")
	}
	a.Receipts = 0
	// Stage a release, then change the build before the final commit
	// check. A healthy replacement alone must not release the batch.
	before, err := l.rollout(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = h.fleetAction(ctx, "exit", []string{"a"}, before, func(tx *sql.Tx) error {
		a.Build = &current
		_, err := tx.ExecContext(ctx, `DELETE FROM fleet_rollout`)
		return err
	})
	if err == nil || !inventory(t, h)[0].Maintenance {
		t.Fatal("released a replacement that did not match the target")
	}
	a.Build = &target
	fleetChange(t, h, "quarantine", "c")
	r, err = advance(first)
	if err != nil || r.Phase != "ready" || r.Index != 1 || !strings.Contains(strings.Join(r.Blockers, " "), "available") {
		t.Fatalf("expected a safe inter-batch pause: %+v %v", r, err)
	}
	if v := inventory(t, h); v[0].Draining || v[1].Draining || !v[2].Quarantined {
		t.Fatal("released the wrong batch")
	}
	// Lose a response. Retry must not consume the next revision.
	fleetChange(t, h, "release", "c")
	before, err = l.rollout(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = h.fleetAction(ctx, "enter", []string{"b"}, before, func(tx *sql.Tx) error {
		h.records["c"].Healthy = false
		_, err := tx.ExecContext(ctx, `DELETE FROM fleet_rollout`)
		return err
	})
	if err == nil || inventory(t, h)[1].Maintenance {
		t.Fatal("lost minimum availability while entering a batch")
	}
	h.records["c"].Healthy = true
	if _, err := advance(first); err == nil {
		t.Fatal("advanced from stale revision")
	}
	r, err = advance(r.Revision)
	if err != nil || r.Index != 1 || r.Phase != "maintenance" {
		t.Fatalf("resume: %+v %v", r, err)
	}
	for _, id := range []string{"b", "c"} {
		h.records[id].Version = target.Version
		h.records[id].Build = &target
		r, err = advance(r.Revision)
		if err != nil {
			t.Fatal(err)
		}
	}
	if r.Phase != "complete" || h.Scheduler.Stats().DrainingAgents != 0 {
		t.Fatalf("completion: %+v", r)
	}
	// Starting a second rollout cannot reuse a revision from the previous one.
	req.Target = &current
	all = inventory(t, h)
	plan, err = fleet.BuildPlan(ctx, all, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	next, err := h.ChangeRollout(ctx, fleet.Command{Action: "start", Request: req}, plan, all)
	if err != nil || next.Revision <= r.Revision {
		t.Fatalf("next upgrade: %+v %v", next, err)
	}
}
