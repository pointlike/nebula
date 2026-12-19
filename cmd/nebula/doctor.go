package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"nebula/internal/fleet"
	"nebula/internal/release"
	"nebula/internal/runs"
	"nebula/internal/scheduler"
)

// Keep the report safe to share: no raw errors, paths, run payloads, agent
// metadata or configuration. A failed check is data, not an HTTP failure.
type doctorReport struct{ fleet.Diagnostics }

func (d *doctorReport) add(check, level, detail, remedy string) {
	d.Findings = append(d.Findings, fleet.Finding{Check: check, Level: level, Detail: detail, Remedy: remedy})
}

func (d *doctorReport) warnIf(check string, warn bool, detail, remedy string) {
	if warn {
		d.add(check, "warning", detail, remedy)
	} else {
		d.add(check, "ok", detail, "")
	}
}

func (c *coordinator) doctor(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var d doctorReport
	d.history(ctx, c)
	if c.certExpires != 0 {
		d.certificate("tls", "Coordinator", time.UnixMicro(c.certExpires))
	}
	agents, err := c.hub.Fleet(ctx)
	if err != nil {
		d.add("agents", "error", "Fleet inventory unavailable.", "Check database connectivity and coordinator logs.")
	} else {
		grants := make(map[string]agentGrant)
		registry := c.registry()
		for id, a := range registry.byID {
			if id != "local" && a.Source != "revoked" {
				grants[id] = agentGrant{Pool: a.Pool, Disabled: a.Disabled}
			}
		}
		if registry.shared != "" {
			for _, a := range agents {
				if _, named := registry.byID[a.ID]; !named {
					grants[a.ID] = agentGrant{Pool: "general"}
				}
			}
		}
		d.agents(agents, grants)
		if len(c.hub.Extensions) > 0 {
			d.extensions(fleet.Extensions(c.hub.Extensions, agents))
		}
		if len(c.hub.Bindings) > 0 {
			missing := 0
			for _, b := range c.hub.Bindings {
				if len(fleet.BindingAgents(b, agents)) == 0 {
					missing++
				}
			}
			d.warnIf("bindings", missing != 0,
				fmt.Sprintf("%d bindings; %d without a matching agent.", len(c.hub.Bindings), missing),
				"Compare nebula resources with the --bindings and --extension grants on each agent.")
		}
	}
	stats := c.scheduler.Stats()
	d.scheduling(stats)
	limits := c.management().Config.Settings
	d.warnIf("admission", limits.MaxRuns > 0 && stats.Runs >= limits.MaxRuns || limits.MaxReady > 0 && stats.Ready >= limits.MaxReady,
		fmt.Sprintf("Admitted runs: %d of %d. Ready attempts: %d of %d.", stats.Runs, limits.MaxRuns, stats.Ready, limits.MaxReady),
		"Check queue holds and worker capacity before raising maxRuns or maxReady.")
	d.artifacts(ctx, c)
	catalogResponse(w, http.StatusOK, d.Diagnostics, nil)
}

// Report counts only. The administrator can inspect names and digests in
// the dedicated inventory without sharing them in a diagnostic report.
func (d *doctorReport) extensions(list []fleet.ExtensionInfo) {
	granted, missing, mismatched := 0, 0, 0
	for _, info := range list {
		if info.Expected == nil {
			continue
		}
		granted++
		var available, mismatch bool
		for _, p := range info.Providers {
			available = available || p.State == "available"
			mismatch = mismatch || p.State == "mismatch"
		}
		if !available {
			missing++
		}
		if mismatch {
			mismatched++
		}
	}
	d.warnIf("extensions", missing+mismatched > 0,
		fmt.Sprintf("%d granted handlers; %d without an available provider, %d with mismatched installations.", granted, missing, mismatched),
		"Use nebula extensions and nebula extension inspect HANDLER to compare coordinator grants and agent bundles.")
}

func (d *doctorReport) history(ctx context.Context, c *coordinator) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	db := "SQLite"
	if c.term == nil {
		d.add("leadership", "ok", "Single coordinator; no election required.", "")
	} else {
		db = "PostgreSQL"
		epoch := c.term.lease.Epoch
		active, err := c.ledger.LeaderActive(ctx, epoch)
		if err != nil || !active || !c.term.valid() {
			d.add("leadership", "error", "Cannot confirm a live leader lease.", "Check PostgreSQL connectivity and route traffic only to a replica passing /leaderz.")
		} else {
			d.add("leadership", "ok", fmt.Sprintf("Active PostgreSQL leader at epoch %d.", epoch), "")
		}
	}

	// Limit by indexed start time *before* looking for interruptions. A
	// status filter could scan all history when nothing is interrupted.
	page, err := c.store.Page(ctx, runs.PageQuery{Limit: 32})
	if err != nil {
		d.add("database", "error", "Cannot read recent "+db+" history.", "Check database access and coordinator logs; run offline doctor for storage checks.")
		return
	}
	d.add("database", "ok", db+" history is readable.", "")
	stale := make(map[string]string)
	for _, run := range page.Runs {
		if run.Status == "interrupted" {
			stale[run.ID] = run.Status
		}
	}
	// Lease rows also survive successful attempts for receipt replay. Only a
	// dispatch at the journal tail proves an outcome was still outstanding.
	waits, err := c.store.Waits(ctx, stale)
	if err != nil {
		d.add("attempts", "error", "Cannot inspect interrupted runs.", "Check coordinator logs and verify the journal offline.")
		return
	}
	var missing int
	for _, w := range waits {
		if w.Indeterminate != nil {
			missing++
		}
	}
	recovering := c.hub.Recovering()
	d.warnIf("attempts", len(stale)+recovering > 0,
		fmt.Sprintf("Recent runs checked: %d. Stale heartbeats: %d. Stale runs ending in a dispatch with no recorded outcome: %d. Remote attempts in recovery: %d.", len(page.Runs), len(stale), missing, recovering),
		"Inspect interrupted runs and agent receipts. Verify external effects before repeating any step.")
}

func (d *doctorReport) artifacts(ctx context.Context, c *coordinator) {
	if c.artifacts == "" {
		d.add("artifacts", "ok", "No artifact store configured.", "")
		return
	}
	dir, err := os.OpenRoot(filepath.Join(c.artifacts, "sha256"))
	if err != nil {
		d.add("artifacts", "error", "Cannot open the artifact directory.", "Check the volume mount and directory permissions for the coordinator.")
		return
	}
	dir.Close()
	detail := "Opened the local artifact directory."
	if c.objects != nil && c.objects.Remote() {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := c.ledger.CheckRemote(ctx, c.objects); err != nil {
			d.add("artifacts", "error", "Cannot verify the S3 ownership marker.", "Check journal access, S3 connectivity, read permissions and the registered prefix.")
			return
		}
		detail = "Opened the local cache and matched the S3 ownership marker to the journal."
	}
	d.add("artifacts", "ok", detail+" Writes and object contents were not tested.", "")
}

func (d *doctorReport) certificate(check, subject string, expires time.Time) {
	date := expires.UTC().Format(time.RFC3339)
	remaining := time.Until(expires)
	if remaining <= 0 {
		d.add(check, "error", subject+" certificate expired at "+date+".", "Renew the certificate and restart the affected service.")
		return
	}
	d.warnIf(check, remaining <= 30*24*time.Hour, subject+" certificate expires at "+date+".", "Arrange certificate rotation before expiry.")
}

func (d *doctorReport) agents(agents []fleet.Agent, grants map[string]agentGrant) {
	current := release.Current()
	var connected, unhealthy, offlinePending, skew, incompatible int
	var cpu, memory, disk, slots int
	var earliest int64
	expected := make(map[string]bool)
	for id, g := range grants {
		if !g.Disabled {
			expected[id] = true
		}
	}
	for _, a := range agents {
		if !a.Connected {
			offlinePending += a.Pending
			if grants == nil {
				expected[a.ID] = true
			}
			continue
		}
		delete(expected, a.ID)
		connected++
		if !a.Healthy {
			unhealthy++
		}
		if a.CertExpires != 0 && (earliest == 0 || a.CertExpires < earliest) {
			earliest = a.CertExpires
		}
		if a.ID != "local" {
			if a.Protocol < current.MinProtocol || a.Protocol > current.MaxProtocol {
				incompatible++
			} else if !a.Matches(current) || a.Protocol != current.MaxProtocol {
				skew++
			}
		}
		if pressured(a.Used.CPUMillis, a.Capacity.CPUMillis) {
			cpu++
		}
		if pressured(a.Used.Memory, a.Capacity.Memory) {
			memory++
		}
		if pressured(a.Used.Disk, a.Capacity.Disk) {
			disk++
		}
		if pressured(int64(a.Running), int64(a.MaxConcurrent)) {
			slots++
		}
	}
	d.warnIf("agents", connected == 0 || len(expected)+unhealthy+offlinePending > 0,
		fmt.Sprintf("Connected: %d (%d unhealthy). Offline: %d. Pending assignments on offline agents: %d.", connected, unhealthy, len(expected), offlinePending),
		"Run nebula agents --unhealthy. Check agent processes, network access and registration credentials.")
	if earliest != 0 {
		d.certificate("agent-tls", "Soonest-expiring agent", time.UnixMicro(earliest))
	}
	if incompatible > 0 {
		d.add("versions", "error", fmt.Sprintf("%d connected agents outside supported protocols %d–%d.", incompatible, current.MinProtocol, current.MaxProtocol), "Install agents with a compatible protocol.")
	} else {
		d.warnIf("versions", skew > 0, fmt.Sprintf("Coordinator %s (protocols %d–%d). Connected agents with an older protocol or a different or unknown build: %d.", current.Version, current.MinProtocol, current.MaxProtocol, skew),
			"Review nebula agents and check upgrade compatibility before aligning versions.")
	}
	d.warnIf("resources", cpu+memory+disk+slots > 0,
		fmt.Sprintf("Agents at ≥90%% of declared capacity: CPU %d, memory %d, disk %d, slots %d (scheduler reservations).", cpu, memory, disk, slots),
		"Inspect agent reservations and workspace holds; reduce concurrency or add capacity.")
}

func pressured(used, capacity int64) bool {
	return capacity > 0 && used >= capacity-capacity/10
}

func (d *doctorReport) scheduling(s scheduler.Stats) {
	b := s.Blocked
	d.warnIf("scheduling", s.Ready > 0 || s.Agents == s.DrainingAgents,
		fmt.Sprintf("%d ready: %d without an eligible agent, %d waiting for capacity, %d in paused queues. Blocked by limits: queue %d, run %d, concurrency group %d. Draining agents: %d of %d.",
			s.Ready, b.NoAgent, b.Capacity, b.QueuePaused, b.QueueLimit, b.RunLimit, b.Concurrency, s.DrainingAgents, s.Agents),
		"Run nebula explain RUN to check placement, drains, queue controls and concurrency limits.")
}
