package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"modernc.org/sqlite"
	"nebula/internal/access"
	"nebula/internal/catalog"
	"nebula/internal/postgres"
	"nebula/internal/telemetry/export/otlp"
	"nebula/internal/trigger"
)

// One timer for the entire catalog. Configuration commits interrupt the wait.
// Schedule advancement stays independent of JavaScript and run capacity.
func (c *coordinator) schedules() {
	s := c.ledger.Catalog.Triggers
	var sweep time.Time
	for c.ctx.Err() == nil {
		now := time.Now()
		if !now.Before(sweep) {
			if err := c.ledger.Access.Expire(c.ctx, now.AddDate(0, 0, -c.cfg.AuditRetentionDays)); err != nil && c.ctx.Err() == nil {
				fmt.Fprintln(c.logs, "audit retention:", err)
			}
			if err := s.Expire(c.ctx, now.AddDate(0, 0, -c.cfg.DeliveryRetentionDays)); err != nil && c.ctx.Err() == nil {
				fmt.Fprintln(c.logs, "trigger retention:", err)
			}
			sweep = now.Add(time.Hour)
		}
		next, err := s.Advance(c.ctx, now)
		if err != nil && c.ctx.Err() == nil {
			fmt.Fprintln(c.logs, "trigger schedules:", err)
			next = time.Now().Add(time.Second)
		}
		if next.IsZero() || next.After(sweep) {
			next = sweep
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-c.ctx.Done():
		case <-s.Schedules():
		case <-timer.C:
		}
		timer.Stop()
	}
}

// Serialize delivery evaluation in receipt order. Only admission is serialized:
// ordinary runs start concurrently, subject to the same global limits as the UI.
func (c *coordinator) deliveries() {
	s := c.ledger.Catalog.Triggers
	// A second SQLite connection (e.g. a waiting-run cancellation from the
	// standalone UI) can also produce a completion without an in-process wake.
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for c.ctx.Err() == nil {
		c.mu.Lock()
		full := c.drained != nil || len(c.restarts) != 0 || len(c.live) >= c.cfg.MaxRuns
		c.mu.Unlock()
		if !full {
			w, err := s.Pending(c.ctx)
			if err == nil {
				err = c.deliver(w)
			}
			switch {
			case err == nil, errors.Is(err, catalog.ErrConflict), errors.Is(err, trigger.ErrConflict):
				continue
			case errors.Is(err, sql.ErrNoRows), errors.Is(err, errCapacity), c.ctx.Err() != nil:
			default:
				fmt.Fprintln(c.logs, "trigger inbox:", err)
			}
		}
		select {
		case <-c.ctx.Done():
		case <-s.Deliveries():
		case <-tick.C:
		}
	}
}

func (c *coordinator) prepareDelivery(ctx context.Context, w trigger.Work) (*catalog.Launch, error) {
	t := w.Trigger
	input, matched, err := c.ledger.Catalog.Triggers.Evaluate(ctx, t, w.Event)
	if err != nil || !matched {
		return nil, err
	}
	plan, err := c.ledger.Catalog.Prepare(ctx, t.Project, t.Pipeline, catalog.Parameters{Revision: w.Revision, Input: input}, true, c.timeout)
	if err != nil {
		return nil, err
	}
	if plan.Program.Queue != "default" {
		if _, ok := c.cfg.Queues[plan.Program.Queue]; !ok {
			return nil, errors.New("unknown queue")
		}
	}
	if !slices.Contains([]string{"idle", "low", "normal", "high", "critical"}, plan.Program.Priority) {
		return nil, errors.New("invalid priority")
	}
	return plan, nil
}

func (c *coordinator) deliver(w trigger.Work) error {
	start := time.Now()
	plan, err := c.prepareDelivery(c.ctx, w)
	if c.obs != nil {
		c.obs.TriggerTime.Observe(time.Since(start))
	}
	if c.ctx.Err() != nil {
		return c.ctx.Err()
	}
	if err != nil {
		var dbErr *sqlite.Error
		if errors.As(err, &dbErr) || postgres.Error(err) {
			return err
		}
		return c.ledger.Catalog.Triggers.Reject(c.ctx, w, "invalid", err.Error())
	}
	if plan == nil {
		return c.ledger.Catalog.Triggers.Reject(c.ctx, w, "filtered", "")
	}
	plan.Delivery = &w
	a := admission{fresh: true, launch: plan}
	if c.obs != nil && c.obs.traces != nil {
		a.link = otlp.EventParent("nebula.delivery", w.ID)
	}
	_, err = c.launch(newRunID(), plan.Program, a)
	if errors.Is(err, access.ErrDenied) {
		return c.ledger.Catalog.Triggers.Reject(c.ctx, w, "invalid", "execution identity or revision not authorized")
	}
	if err == nil && c.obs != nil {
		if c.obs.traces != nil {
			span := otlp.Span{Operation: "nebula.delivery", EventID: w.ID, Status: "submitted",
				Start: start.UnixMicro(), End: time.Now().UnixMicro()}
			if w.Receipt != "" {
				span.Link = otlp.EventParent("nebula.ingest", w.Receipt)
			}
			c.obs.traces.Record(span)
		}
		c.obs.DeliveryLag.Observe(elapsed(w.Received, time.Now().UnixMicro()))
		if w.Scheduled != 0 {
			c.obs.ScheduleLag.Observe(elapsed(w.Scheduled, w.Received))
		}
	}
	return err
}

type testDelivery struct {
	Status string          `json:"status"`
	Input  json.RawMessage `json:"input,omitempty"`
	Error  string          `json:"error,omitempty"`
}

func (c *coordinator) testDelivery(ctx context.Context, t trigger.Trigger, event json.RawMessage) testDelivery {
	plan, err := c.prepareDelivery(ctx, trigger.Work{Trigger: t, Revision: t.Revision, Event: event})
	if err != nil {
		return testDelivery{Status: "invalid", Error: err.Error()}
	}
	if plan == nil {
		return testDelivery{Status: "filtered"}
	}
	return testDelivery{Status: "matched", Input: json.RawMessage(plan.Program.Input)}
}
