package main

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"nebula/internal/access"
	"nebula/internal/admin"
	"nebula/internal/catalog"
	"nebula/internal/maintenance"
	"nebula/internal/postgres"
)

// File settings seed a new installation once. A restart, including election
// of a new leader, must not undo changes made through the management API.
func (cfg serverConfig) seedManagement() admin.Config {
	queues := map[string]admin.Queue{"default": {Weight: 1}}
	for name, q := range cfg.Queues {
		queues[name] = admin.Queue{Weight: q.Weight, MaxConcurrentRuns: q.MaxConcurrentRuns}
	}
	pools := map[string]admin.Pool{cmp.Or(cfg.LocalPool, "general"): {}}
	if cfg.Agents == nil {
		pools["general"] = admin.Pool{} // Legacy shared-key workers.
	}
	for _, g := range cfg.Agents {
		pools[g.Pool] = admin.Pool{}
	}
	retention := admin.Retention(cfg.Retention)
	return admin.Config{
		Queues: queues, Pools: pools, Retention: &retention,
		Settings: &admin.Settings{
			MaxRuns: cfg.MaxRuns, MaxReady: cfg.MaxReady,
			PreemptForCritical: &cfg.PreemptForCritical,
			MaxPendingEvents:   cfg.MaxPendingEvents, MaxPendingBytes: cfg.MaxPendingBytes,
			AuditRetentionDays: cfg.AuditRetentionDays, DeliveryRetentionDays: cfg.DeliveryRetentionDays,
		},
	}
}

// management is an immutable snapshot. The zero-value coordinator used by
// standalone handlers and tests has only its deployment configuration.
func (c *coordinator) management() *admin.State {
	if s := c.adminState.Load(); s != nil {
		return s
	}
	return &admin.State{Config: c.cfg.seedManagement()}
}

func (c *coordinator) openManagement(ctx context.Context) error {
	if err := c.initRegistrations(ctx); err != nil {
		return err
	}
	s, seeded, err := admin.OpenChecked(ctx, c.ledger.AdminDB(), c.cfg.seedManagement(), c.checkPolicy)
	if err != nil {
		return err
	}
	if c.logs != nil {
		source := "restored from database"
		if seeded {
			source = "seeded from deployment configuration"
		}
		fmt.Fprintf(c.logs, "Coordinator mode: configuration revision %d %s; automatic retention from managed settings\n", s.Version, source)
	}
	c.adminState.Store(&s)
	c.ledger.Access.GrantOwner = func(g access.Grant) string {
		return c.management().Owners[admin.GrantKey(admin.Grant(g))]
	}
	c.applyScheduling(&s)
	return nil
}

// The access service owns the grants table. Include its current grants (also
// editable through /api/access) at the point a plan is built or verified.
func (c *coordinator) desiredState(p *access.Policy) admin.State {
	s := *c.management()
	s.Config.Grants = make([]admin.Grant, len(p.Grants))
	for i, g := range p.Grants {
		s.Config.Grants[i] = admin.Grant(g)
	}
	return s
}

// Resolve the required positive limits before producing a plan. The saved
// plan must not acquire different implicit values at apply time.
func inheritLimits(to, from *admin.Settings) {
	if to == nil {
		return
	}
	to.MaxRuns = cmp.Or(to.MaxRuns, from.MaxRuns)
	to.MaxReady = cmp.Or(to.MaxReady, from.MaxReady)
	to.AuditRetentionDays = cmp.Or(to.AuditRetentionDays, from.AuditRetentionDays)
	to.DeliveryRetentionDays = cmp.Or(to.DeliveryRetentionDays, from.DeliveryRetentionDays)
	to.MaxPendingEvents = cmp.Or(to.MaxPendingEvents, from.MaxPendingEvents)
	to.MaxPendingBytes = cmp.Or(to.MaxPendingBytes, from.MaxPendingBytes)
	to.PreemptForCritical = cmp.Or(to.PreemptForCritical, from.PreemptForCritical)
}

func (c *coordinator) checkPolicy(cfg admin.Config) error {
	s := cfg.Settings
	if s == nil || cfg.Retention == nil || s.MaxRuns < 1 || s.MaxReady < 1 ||
		s.MaxPendingEvents < 1 || s.MaxPendingBytes < 1 || s.PreemptForCritical == nil ||
		s.AuditRetentionDays < 1 || s.AuditRetentionDays > 3650 ||
		s.DeliveryRetentionDays < 1 || s.DeliveryRetentionDays > 3650 {
		return errors.New("incomplete or invalid coordinator settings")
	}
	r, err := maintenance.Settings(*cfg.Retention).Policy()
	if err != nil {
		return err
	}
	if r.UnusedArtifacts != 0 && postgres.IsDB(c.ledger.AdminDB()) {
		return errors.New("shared storage does not support local unusedArtifacts retention")
	}
	return c.validatePools(cfg)
}

// Check dependencies only when archiving. Accepted runs keep their original
// queue; they must still be able to resume after a coordinator restart.
func (c *coordinator) checkArchives(ctx context.Context, tx *sql.Tx, before, requested admin.Config) error {
	archived := make(map[string]bool)
	for name, q := range requested.Queues {
		if q.Archived && !before.Queues[name].Archived {
			archived[name] = true
		}
	}
	var scope, queue string
	var err error
	if tx == nil {
		scope, queue, err = catalog.QueueInUse(ctx, c.ledger.AdminReader(), archived)
	} else {
		scope, queue, err = catalog.QueueInUse(ctx, tx, archived)
	}
	if scope != "" {
		return fmt.Errorf("%w: move %s off queue %q before archiving it", admin.ErrConflict, scope, queue)
	}
	return err
}

func (c *coordinator) checkChange(u access.Principal, after admin.Config) (access.GrantChanges, error) {
	if err := c.checkPolicy(after); err != nil {
		return access.GrantChanges{}, err
	}
	grants := make([]access.Grant, len(after.Grants))
	for i, g := range after.Grants {
		grants[i] = access.Grant(g)
	}
	delta, err := u.Policy.GrantChanges(grants)
	if delta.Changed() && !c.requiresLogin(u.Policy) {
		return access.GrantChanges{}, access.ErrDenied
	}
	return delta, err
}

func (c *coordinator) planConfiguration(ctx context.Context, u access.Principal, req admin.Request) (admin.Plan, error) {
	current := c.desiredState(u.Policy)
	inheritLimits(req.Config.Settings, current.Config.Settings)
	plan, next, err := admin.Build(current, req)
	if err != nil {
		return admin.Plan{}, err
	}
	_, err = c.checkChange(u, next.Config)
	if err == nil {
		err = c.checkArchives(ctx, nil, current.Config, req.Config)
	}
	if !u.Valid() {
		return admin.Plan{}, access.ErrDenied
	}
	return plan, err
}

// Serialize only the final check, transaction and snapshot swap with run
// admission. Neither config evaluation nor HTTP I/O happens under these locks.
func (c *coordinator) applyConfiguration(ctx context.Context, u access.Principal, plan admin.Plan) (admin.State, error) {
	current := c.desiredState(u.Policy)
	next, err := admin.Verify(current, plan)
	if err != nil {
		return admin.State{}, err
	}
	delta, err := c.checkChange(u, next.Config)
	if err != nil {
		return admin.State{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if !u.Valid() || !u.Admin() {
		return admin.State{}, access.ErrDenied
	}
	if c.management().Version != current.Version {
		return admin.State{}, admin.ErrConflict
	}
	if len(plan.Changes) == 0 {
		return current, nil
	}
	// A worker may have enrolled since preview.
	if err := c.validatePools(next.Config); err != nil {
		return admin.State{}, err
	}
	keys := make([]string, len(plan.Changes))
	updateAccess, updateScheduling := delta.Changed(), false
	for i, change := range plan.Changes {
		keys[i] = change.Key
		if strings.HasPrefix(change.Key, "projects/") {
			updateAccess = true
		}
		if change.Key == "settings" || strings.HasPrefix(change.Key, "queues/") {
			updateScheduling = true
		}
	}
	target := fmt.Sprintf("revision %d: %s", next.Version, strings.Join(keys, ", "))
	err = c.ledger.Access.CommitConfiguration(ctx, u, delta, target, func(tx *sql.Tx) error {
		if err := c.checkArchives(ctx, tx, current.Config, plan.Request.Config); err != nil {
			return err
		}
		return admin.Save(ctx, tx, plan, next, u.Name)
	}, func() { c.adminState.Store(&next) })
	if err != nil {
		return admin.State{}, err
	}
	if updateAccess {
		c.refreshAccessLocked()
	}
	if updateScheduling {
		c.applyScheduling(&next)
	}
	return next, nil
}
