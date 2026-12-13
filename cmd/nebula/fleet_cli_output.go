package main

import (
	"bufio"
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"nebula/internal/fleet"
	"nebula/internal/release"
	"nebula/internal/simulation"
)

func printFleet(out io.Writer, value any) error {
	// Buffer the tabwriter's individual cell writes for large inventories.
	buf := bufio.NewWriter(out)
	w := tabwriter.NewWriter(buf, 0, 4, 2, ' ', 0)
	switch v := value.(type) {
	case release.Manifest:
		fmt.Fprintf(w, "Nebula %s · agent protocol %d–%d · storage %d · history %d\n", v.Version, v.MinProtocol, v.MaxProtocol, v.Storage, v.History)
	case fleet.View:
		fmt.Fprintf(w, "Coordinator %s · %d agents\n", v.Current.Version, len(v.Agents))
		fmt.Fprintln(w, "Agent\tPool\tVersion\tProtocol\tState\tHealth\tHolds\tRunning\tLabels\tIssues")
		for i := range v.Agents {
			a := &v.Agents[i]
			health := "healthy"
			if !a.Connected {
				health = "offline"
			} else if !a.Healthy {
				health = "unhealthy"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\t%s\t%d\t%s\t%s\n", a.ID, a.Pool, a.Version, a.Protocol, a.State, health, fleetHolds(a), a.Running, strings.Join(a.Labels, ","), fleetIssues(a))
		}
	case fleet.Agent:
		fmt.Fprintf(w, "%s · %s · %s/%s · %s (protocol %d)\n", v.ID, v.State, v.OS, v.Arch, v.Version, v.Protocol)
		fmt.Fprintf(w, "Pool\t%s\nLabels\t%s\nHandlers\t%s\n", v.Pool, strings.Join(v.Labels, ", "), strings.Join(v.Handlers, ", "))
		fmt.Fprintf(w, "Health\tconnected=%t healthy=%t\nSince\t%s\nLast seen\t%s\n", v.Connected, v.Healthy, fleetTime(v.Since), fleetTime(v.LastSeen))
		fmt.Fprintf(w, "Holds\t%s\n", fleetHolds(&v))
		fmt.Fprintf(w, "Work\t%d running, %d pins, %d pending, %d receipts\n", v.Running, v.Pins, v.Pending, v.Receipts)
		fmt.Fprintf(w, "CPU used\t%d / %d mCPU\n", v.Used.CPUMillis, v.Capacity.CPUMillis)
		fmt.Fprintf(w, "Memory used\t%s / %s\n", formatSize(v.Used.Memory), fleetLimit(v.Capacity.Memory))
		fmt.Fprintf(w, "Disk used\t%s / %s\n", formatSize(v.Used.Disk), fleetLimit(v.Capacity.Disk))
		if v.MaxConcurrent > 0 {
			fmt.Fprintf(w, "Slots\t%d\n", v.MaxConcurrent)
		}
		for _, d := range v.Extensions {
			fmt.Fprintf(w, "Installed\t%s@%s · %s\n", d.Name, d.Version, d.Digest)
		}
		fmt.Fprintf(w, "Fingerprint\t%s\n", v.Fingerprint)
		if v.CertExpires != 0 {
			fmt.Fprintf(w, "Certificate expires\t%s\n", fleetTime(v.CertExpires))
		}
		if issues := fleetIssues(&v); issues != "" {
			fmt.Fprintf(w, "Issues\t%s\n", issues)
		}
		for _, event := range v.Events {
			fmt.Fprintf(w, "%s\t%s %s\n", fleetTime(event.At), event.Kind, event.Reason)
		}
	case fleet.Plan:
		printFleetPlan(w, v)
	case *fleet.Rollout:
		printFleetRollout(w, v)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	return buf.Flush()
}

func fleetTime(us int64) string {
	if us == 0 {
		return "unknown"
	}
	return time.UnixMicro(us).UTC().Format(time.RFC3339)
}

func fleetLimit(bytes int64) string {
	if bytes == 0 {
		return "unmetered"
	}
	return formatSize(bytes)
}

func fleetHolds(a *fleet.Agent) string {
	var holds []string
	if a.Maintenance {
		holds = append(holds, "maintenance")
	}
	if a.ManualDrain {
		holds = append(holds, "drain")
	}
	if a.Quarantined {
		holds = append(holds, "quarantine")
	}
	return cmp.Or(strings.Join(holds, ","), "—")
}

func fleetIssues(a *fleet.Agent) string {
	blockers := strings.Join(a.Blockers, "; ")
	if blockers != "" && a.Problem != "" && !slices.Contains(a.Blockers, a.Problem) {
		return a.Problem + "; " + blockers
	}
	return cmp.Or(blockers, a.Problem)
}

func printFleetPlan(w io.Writer, p fleet.Plan) {
	fmt.Fprintf(w, "%s plan · coordinator %s · minimum available %d\n", p.Kind, p.Current.Version, p.MinAvailable)
	if p.Target != nil {
		fmt.Fprintf(w, "Target %s · compatible=%t · rollback compatible=%t\n", p.Target.Version, p.Compatible, p.Rollback)
	}
	for _, reason := range p.Blockers {
		fmt.Fprintln(w, "Blocked:", reason)
	}
	for _, warning := range p.Warnings {
		fmt.Fprintln(w, "Warning:", warning)
	}
	if p.Baseline != nil {
		fmt.Fprintln(w, "Batch\tAvailable\tRuns/h\tP95\tPeak queue\tUnfinished\tAgents")
		fmt.Fprintf(w, "Baseline\t—\t%s\t—\n", fleetMetrics(p.Baseline))
	} else {
		fmt.Fprintln(w, "Batch\tAvailable\tAgents")
	}
	for i, batch := range p.Batches {
		fmt.Fprintf(w, "%d\t%d\t", i+1, batch.Available)
		if p.Baseline != nil {
			fmt.Fprintf(w, "%s\t", fleetMetrics(batch.Projected))
		}
		fmt.Fprintln(w, strings.Join(batch.IDs, ", "))
	}
	for i, batch := range p.Batches {
		if len(batch.Stalled) != 0 {
			fmt.Fprintf(w, "Batch %d · no completions: %s\n", i+1, strings.Join(batch.Stalled, ", "))
		}
	}
}

func fleetMetrics(m *simulation.Metrics) string {
	if m == nil {
		return "—\t—\t—\t—"
	}
	p95 := "—"
	if m.Completed > 0 {
		p95 = (time.Duration(m.P95Us) * time.Microsecond).String()
	}
	return fmt.Sprintf("%.2f\t%s\t%d\t%d", m.Throughput, p95, m.MaxBacklog, m.Unfinished)
}

func printFleetRollout(w io.Writer, r *fleet.Rollout) {
	if r == nil {
		fmt.Fprintln(w, "No upgrade rollout.")
		return
	}
	fmt.Fprintf(w, "Upgrade %s · revision %d · started %s\n", r.Phase, r.Revision, fleetTime(r.Started))
	if r.Plan.Target != nil {
		fmt.Fprintf(w, "Target %s · minimum available %d\n", r.Plan.Target.Version, r.Plan.MinAvailable)
	}
	if r.Index >= 0 && r.Index < len(r.Plan.Batches) {
		fmt.Fprintf(w, "Batch %d/%d: %s\n", r.Index+1, len(r.Plan.Batches), strings.Join(r.Plan.Batches[r.Index].IDs, ", "))
	}
	for _, reason := range r.Blockers {
		fmt.Fprintln(w, "Cannot advance:", reason)
	}
	switch r.Phase {
	case "aborted":
		fmt.Fprintln(w, "Existing maintenance holds are retained. Inspect agents before using maintenance exit.")
	case "ready":
		if len(r.Blockers) != 0 {
			fmt.Fprintln(w, "Between batches. Restore availability before advancing.")
		}
	case "entering":
		fmt.Fprintln(w, "Wait for maintenance before installing the target build.")
	case "maintenance":
		if len(r.Blockers) != 0 {
			fmt.Fprintln(w, "Install the target build with your deployment tools and reconnect the listed agents.")
		}
	}
	if (r.Phase == "maintenance" || r.Phase == "ready") && len(r.Blockers) == 0 {
		fmt.Fprintf(w, "To continue: nebula upgrade advance --revision %d\n", r.Revision)
	}
}
