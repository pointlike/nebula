package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"nebula/internal/dashboard"
	"nebula/internal/forecast"
	"nebula/internal/history"
	"nebula/internal/insights"
)

func insightCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(logs)
	path := flags.String("db", "runs.db", "SQLite history file")
	var q insights.Query
	var since time.Duration
	compare := args[0] == "compare"
	if !compare {
		flags.DurationVar(&since, "since", 24*time.Hour, "time window ending now")
		flags.StringVar(&q.Project, "project", "", "filter by project")
		flags.StringVar(&q.Pipeline, "pipeline", "", "filter by pipeline")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if compare && flags.NArg() != 2 {
		return errors.New("usage: nebula compare [--db PATH] BASELINE CANDIDATE")
	}
	if !compare && (flags.NArg() > 1 || since < time.Microsecond || since > 366*24*time.Hour) {
		return errors.New("usage: nebula insights [--db PATH] [--since 24h] [--project NAME] [--pipeline NAME] [RUN]")
	}
	db, err := history.OpenExisting(ctx, *path)
	if err != nil {
		return err
	}
	defer db.Close()
	svc := insights.Service{Store: db}
	var report any
	switch {
	case compare:
		report, err = svc.Compare(ctx, flags.Arg(0), flags.Arg(1))
	case flags.NArg() == 1:
		report, err = svc.Analyze(ctx, flags.Arg(0))
	default:
		q.To = time.Now().UnixMicro()
		q.From = q.To - since.Microseconds()
		for {
			more, err := db.ProjectStats(ctx, 64)
			if err != nil {
				return err
			}
			if !more {
				break
			}
		}
		report, err = svc.Overview(ctx, q)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}

const sampleInterval = 5 * time.Second

// Keep potentially expensive reads and rebuilds off the execution connection.
// Loss of analytics must not prevent the coordinator accepting or waking runs.
func startInsights(parent context.Context, path string, logs io.Writer, obs *observation) (*dashboard.Insights, func()) {
	db, err := history.OpenAnalytics(parent, path)
	if err != nil {
		fmt.Fprintln(logs, "insights unavailable:", err)
		if obs != nil {
			obs.simulation = nil
		}
		return nil, func() {}
	}
	ctx, cancel := context.WithCancel(parent)
	if err := db.InitSamples(ctx); err != nil {
		fmt.Fprintln(logs, "system samples unavailable:", err)
	}
	if obs != nil {
		obs.completed = make(chan string, 1024)
		if obs.simulation != nil {
			if err := db.InitSimulation(ctx); err != nil {
				fmt.Fprintln(logs, "simulation recording unavailable:", err)
				obs.Dropped.Add(1)
				obs.simulation = nil
			}
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		next := time.NewTimer(0)
		defer next.Stop()
		var sample, record <-chan time.Time
		if obs != nil {
			if obs.simulation != nil {
				flush := time.NewTicker(250 * time.Millisecond)
				defer flush.Stop()
				record = flush.C
				obs.simulation.flush(db)
			}
			tick := time.NewTicker(sampleInterval)
			defer tick.Stop()
			sample = tick.C
			obs.sample(ctx, db)
		}
		var failed bool
		var sweep time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-next.C:
				var more bool
				var err error
				if obs != nil && len(obs.completed) > 0 {
					n := min(len(obs.completed), 64)
					ids := make([]string, n)
					for i := range ids {
						ids[i] = <-obs.completed
					}
					err = db.ProjectCompleted(ctx, ids)
					more = len(obs.completed) > 0
				}
				if err == nil && time.Now().After(sweep) {
					var pending bool
					pending, err = db.ProjectStats(ctx, 64)
					more = more || pending
					if !pending && obs != nil {
						sweep = time.Now().Add(10 * time.Second)
					}
				}
				if err != nil && !failed && ctx.Err() == nil {
					fmt.Fprintln(logs, "insights projection:", err)
				}
				failed = err != nil
				if more && !failed {
					next.Reset(10 * time.Millisecond)
				} else {
					next.Reset(time.Second)
				}
			case <-sample:
				obs.sample(ctx, db)
			case <-record:
				obs.simulation.flush(db)
			}
		}
	}()
	api := &dashboard.Insights{Service: insights.Service{Store: db}, Revision: db.Revision}
	api.Forecast = forecast.Observer{Profiles: forecast.New(db), Identity: db.RunIdentity}
	api.Simulation = simulationHandler(db, obs)
	api.System = func(ctx context.Context, from, to int64) (insights.System, error) {
		report := insights.System{Alerts: []insights.Alert{}}
		if obs != nil {
			obs.live(&report)
		}
		series, interval, err := db.Samples(ctx, from, to)
		report.Series, report.IntervalUs = series, interval
		return report, err
	}
	return api, func() {
		cancel()
		<-done
		if obs != nil && obs.simulation != nil {
			obs.simulation.flush(db)
		}
		db.Close()
	}
}
