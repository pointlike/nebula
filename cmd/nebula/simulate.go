package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"nebula/internal/history"
	"nebula/internal/insights"
	"nebula/internal/orchestration"
	"nebula/internal/simulation"
)

func simulateCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	capture := len(args) > 0 && args[0] == "capture"
	if capture {
		args = args[1:]
	}
	f := flag.NewFlagSet("simulate", flag.ContinueOnError)
	f.SetOutput(logs)
	var src simulationSource
	f.StringVar(&src.db, "db", "", "SQLite history file (default runs.db)")
	f.StringVar(&src.server, "server", "", "fetch a workload from an administrator endpoint")
	f.StringVar(&src.History, "since", "", "history window ending now (default 24h; d = 24h)")
	f.StringVar(&src.Project, "project", "", "historical project filter")
	f.StringVar(&src.Pipeline, "pipeline", "", "historical pipeline filter")
	var opt simulation.Options
	var flow, fixtures, output string
	var iterations int
	var seed int64
	var jsonOutput bool
	if capture {
		f.StringVar(&output, "out", "", "write a new workload file (default stdout)")
	} else {
		f.StringVar(&src.file, "workload", "", "portable workload JSON, no database required")
		f.StringVar(&flow, "flow", "", "local TypeScript pipeline replacing the recorded graphs")
		f.StringVar(&fixtures, "fixtures", "", "JSON mock responses for --flow")
		f.IntVar(&iterations, "iterations", 0, "override the scenario iteration count")
		f.Int64Var(&seed, "seed", 0, "override the scenario seed")
		f.IntVar(&opt.TraceLimit, "trace", 0, "include up to this many playback events in JSON")
		f.BoolVar(&jsonOutput, "json", false, "write the full JSON report")
	}
	pos, err := parseArgs(f, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 || capture && len(pos) > 0 || (flow == "") != (fixtures == "") || opt.TraceLimit < 0 || opt.TraceLimit > 1000000 {
		return errors.New("usage: nebula simulate [scenario.json|scenario.ts] [--workload FILE | --server URL | --db PATH] [--flow pipeline.ts --fixtures FILE] [--json] | simulate capture [--out FILE]")
	}
	var s simulation.Scenario
	if len(pos) != 0 {
		switch filepath.Ext(pos[0]) {
		case ".ts", ".mts", ".js", ".mjs":
			s, err = orchestration.LoadScenario(ctx, pos[0])
		default:
			err = readSimulationJSON(pos[0], &s)
		}
		if err != nil {
			return err
		}
	}
	f.Visit(func(item *flag.Flag) {
		switch item.Name {
		case "seed":
			s.Seed = seed
		case "iterations":
			s.Iterations = iterations
		}
	})
	model, err := src.load(ctx, s.Baseline)
	if err != nil {
		return err
	}
	if len(model.Runs) == 0 {
		return errors.New("no runs in the selected workload")
	}
	if capture {
		if err := simulation.Validate(model, s); err != nil {
			return err
		}
		if output == "" || output == "-" {
			return json.NewEncoder(out).Encode(model)
		}
		// Never overwrite the source database or an earlier study.
		file, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		if err := errors.Join(json.NewEncoder(file).Encode(model), file.Close()); err != nil {
			os.Remove(output)
			return err
		}
		return nil
	}
	if flow != "" {
		fx, err := os.ReadFile(fixtures)
		if err != nil {
			return err
		}
		opt.Flow, err = orchestration.SimulationFlow(ctx, flow, fx)
		if err != nil {
			return err
		}
	}
	report, err := simulation.Analyze(ctx, model, s, opt)
	if err != nil {
		return err
	}
	if jsonOutput {
		err = json.NewEncoder(out).Encode(report)
	} else {
		err = printSimulation(out, report)
	}
	if err != nil {
		return err
	}
	if len(report.Violations) > 0 {
		return fmt.Errorf("simulation expectations failed: %s", strings.Join(report.Violations, "; "))
	}
	return nil
}

type simulationSource struct {
	simulation.Baseline
	db, server, file string
}

func (src simulationSource) load(ctx context.Context, fallback simulation.Baseline) (*simulation.Workload, error) {
	var w simulation.Workload
	if src.file != "" {
		if src.server != "" || src.db != "" || src.Baseline != (simulation.Baseline{}) {
			return nil, errors.New("--workload cannot be combined with a database, server or history filters")
		}
		return &w, readSimulationJSON(src.file, &w)
	}
	if src.db != "" && src.server != "" {
		return nil, errors.New("choose --db or --server")
	}
	since := cmp.Or(src.History, fallback.History, "24h")
	if days, ok := strings.CutSuffix(since, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 1 || n > 366 {
			return nil, errors.New("history must be between 1 and 366 days")
		}
		since = strconv.Itoa(n*24) + "h"
	}
	span, err := time.ParseDuration(since)
	if err != nil || span < time.Microsecond || span > 366*24*time.Hour {
		return nil, errors.New("expected a history window of up to 366 days, e.g. 24h or 7d")
	}
	to := time.Now().UnixMicro()
	q := insights.Query{From: to - span.Microseconds(), To: to, Project: cmp.Or(src.Project, fallback.Project), Pipeline: cmp.Or(src.Pipeline, fallback.Pipeline)}
	if src.server != "" {
		filter := url.Values{"from": {strconv.FormatInt(q.From, 10)}, "to": {strconv.FormatInt(q.To, 10)}, "project": {q.Project}, "pipeline": {q.Pipeline}, "capture": {"1"}}
		data, err := coordinatorResponse(ctx, src.server, "/api/simulations?"+filter.Encode(), nil)
		if err != nil {
			return nil, err
		}
		defer data.Close()
		return &w, decodeSimulationJSON(data, &w)
	}
	path := cmp.Or(src.db, "runs.db")
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := history.OpenAnalytics(ctx, path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	for {
		more, err := db.ProjectStats(ctx, 64)
		if err != nil {
			return nil, err
		}
		if !more {
			break
		}
	}
	return captureWindow(ctx, db, q, 0)
}

func readSimulationJSON[T any](path string, value *T) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := decodeSimulationJSON(f, value); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// Bound raw input before the decoded graph can be checked against its
// expansion budget. Use the same limit for local and remote captures.
func decodeSimulationJSON[T any](r io.Reader, value *T) error {
	data := &io.LimitedReader{R: r, N: (256 << 20) + 1}
	err := decodeObject(data, value)
	if data.N == 0 {
		return errors.New("simulation JSON exceeds 256 MiB; select a smaller workload")
	}
	return err
}

func printSimulation(out io.Writer, report simulation.Report) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	duration := func(us int64) string {
		// Aggregate queue and execution times can span many agent-years.
		if us > (1<<63-1)/1000 {
			return fmt.Sprintf("%.1fh", float64(us)/3.6e9)
		}
		return (time.Duration(us) * time.Microsecond).String()
	}
	fmt.Fprintf(w, "%s · %s · seed %d\n", cmp.Or(report.Name, "Simulation"), duration(report.DurationUs), report.Seed)
	fmt.Fprintln(w, "Workload\tArrivals\tCompleted\tPer hour\tP95\tFailed\tUnknown\tUnfinished\tPeak queue\tEnd queue")
	row := func(label string, m simulation.Metrics) {
		p95, peak, end := "—", strconv.Itoa(m.MaxBacklog), strconv.Itoa(m.Backlog)
		if m.Completed > 0 {
			p95 = duration(m.P95Us)
		}
		if label == "Observed" {
			peak, end = "—", "—"
		}
		fmt.Fprintf(w, "%s\t%d\t%d\t%.2f\t%s\t%d\t%d\t%d\t%s\t%s\n", label, m.Arrivals, m.Completed, m.Throughput, p95, m.Failed, m.Indeterminate, m.Unfinished, peak, end)
	}
	if report.Observed != nil {
		row("Observed", *report.Observed)
	}
	row("Baseline", report.Baseline)
	c := report.Candidate
	row("Candidate", c.Metrics)
	for _, comp := range report.Comparisons {
		row(comp.Kind+" "+comp.Target, comp.Metrics)
	}
	for _, comp := range report.Comparisons {
		if len(comp.Stalled) > 0 {
			fmt.Fprintf(w, "%s %s · no completions: %s\n", comp.Kind, comp.Target, strings.Join(comp.Stalled, ", "))
		}
	}
	for _, finding := range report.Findings {
		fmt.Fprintln(w, finding)
	}
	for _, d := range report.Calibration {
		if d.ErrorPct != nil {
			fmt.Fprintf(w, "Baseline error · %s: %.2f%%\n", d.Metric, *d.ErrorPct)
		}
	}
	fmt.Fprintf(w, "Attempts %d · retries %d · repeats %d · preemptions %d · blocked %d · final queue %d\n", c.Attempts, c.Retries, c.Recoveries, c.Preemptions, c.Blocked, c.Backlog)
	if len(c.Waiting) > 0 {
		fmt.Fprintln(w, "Queue wait\tReason")
		for _, reason := range slices.Sorted(maps.Keys(c.Waiting)) {
			fmt.Fprintf(w, "%s\t%s\n", duration(c.Waiting[reason]), reason)
		}
	}
	if len(c.Agents) > 0 {
		fmt.Fprintln(w, "Agent\tPool\tAttempts\tUtilization")
		for _, a := range c.Agents {
			fmt.Fprintf(w, "%s\t%s\t%d\t%.1f%%\n", a.ID, a.Pool, a.Attempts, 100*a.Utilization)
		}
	}
	if len(c.Steps) > 0 {
		fmt.Fprintln(w, "Step\tAttempts\tExecution\tQueue\tCritical path")
		for _, s := range c.Steps {
			fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\n", s.Name, s.Attempts, duration(s.ExecutionUs), duration(s.QueueUs), duration(s.CriticalUs))
		}
	}
	if c.Unrecovered {
		fmt.Fprintln(w, "Recovery incomplete at the end of the window.")
	} else if c.RecoveryUs+c.WorkloadRecoveryUs+c.ServiceRecoveryUs > 0 {
		fmt.Fprintf(w, "Recovery · service %s · workload %s · total %s\n", duration(c.ServiceRecoveryUs), duration(c.WorkloadRecoveryUs), duration(c.RecoveryUs))
	}
	if d := report.Distribution; d != nil {
		fmt.Fprintf(w, "%d iterations · expectations met %.1f%% · indeterminate risk %.1f%% · P95 backlog %d\n", d.Iterations, 100*d.PassRate, 100*d.IndeterminateRisk, d.P95Backlog)
	}
	for _, msg := range append(report.Warnings, c.Warnings...) {
		fmt.Fprintln(w, "Note:", msg)
	}
	return w.Flush()
}
