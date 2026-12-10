// Package runs provides the application API shared by the CLI and dashboard.
package runs

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"nebula/internal/engine"
)

var ErrNotFound = errors.New("run not found")

// The journal is authoritative. Heartbeats and console output are separate
// so losing an update cannot affect recovery or claim a dispatch.
type Store interface {
	engine.History
	List(context.Context) ([]Summary, error)
	Revision(context.Context) (int64, error)
	Activity(context.Context, string) (Activity, error)
	Heartbeat(context.Context, string, []Progress) (bool, error)
	CancelRequested(context.Context, string) (bool, error)
	RequestCancel(context.Context, string, int64) (bool, error)
	AppendLogs(context.Context, string, []Log) error
	Logs(context.Context, string, int64) (LogPage, error)
}

type Service struct{ Store Store }

type Summary struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	StartedAt int64  `json:"startedAt,omitempty"`
	EndedAt   int64  `json:"endedAt,omitempty"`
	Version   int    `json:"version"`
	LogCursor int64  `json:"logCursor"`
	Heartbeat int64  `json:"heartbeat,omitempty"`
	Canceling bool   `json:"canceling,omitempty"`
}

type Progress struct {
	ID     engine.ID `json:"id"`
	Status string    `json:"status"`
	engine.Timing
}

type Activity struct {
	At       int64
	Progress []Progress
}

type Log struct {
	ID     engine.ID `json:"id"`
	At     int64     `json:"at"`
	Stream string    `json:"stream"`
	Text   string    `json:"text"`
}

type LogPage struct {
	Cursor int64 `json:"cursor"`
	Logs   []Log `json:"logs"`
}

type Detail struct {
	engine.Trace
	Values map[engine.ID]Values `json:"values,omitempty"`
}

type Values struct {
	InputHash string          `json:"inputHash"`
	Input     json.RawMessage `json:"input,omitempty"`
	Output    json.RawMessage `json:"output,omitempty"`
	Size      int             `json:"size,omitempty"`
}

const staleAfter = 5 * time.Second

func (s Service) List(ctx context.Context) ([]Summary, error) {
	list, err := s.Store.List(ctx)
	cutoff := time.Now().Add(-staleAfter).UnixMicro()
	for i := range list {
		run := &list[i]
		if run.Status == "running" && max(run.StartedAt, run.Heartbeat) < cutoff {
			run.Status = "interrupted"
		}
	}
	return list, err
}

func (s Service) Cancel(ctx context.Context, id string) (bool, error) {
	return s.Store.RequestCancel(ctx, id, time.Now().Add(-staleAfter).UnixMicro())
}

func (s Service) Inspect(ctx context.Context, id string, values bool) (Detail, error) {
	events, err := s.Store.Load(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	if len(events) == 0 {
		return Detail{}, ErrNotFound
	}
	trace, err := engine.Inspect(events)
	if err != nil {
		return Detail{}, err
	}
	if trace.Status == "running" {
		live, err := s.Store.Activity(ctx, id)
		if err != nil {
			return Detail{}, err
		}
		if max(trace.StartedAt, live.At) < time.Now().Add(-staleAfter).UnixMicro() {
			trace.Status = "interrupted"
		} else {
			applyProgress(trace.Nodes, live.Progress)
		}
	}
	detail := Detail{Trace: trace}
	if values {
		detail.Values = make(map[engine.ID]Values)
		var batch []engine.Attempt
		for _, e := range events {
			if e.Kind == engine.Dispatched {
				batch = e.Attempts
				for _, a := range batch {
					detail.Values[a.Invocation] = Values{InputHash: a.InputHash, Input: a.Input}
				}
			}
			if e.Kind != engine.Completed && e.Kind != engine.Canceled {
				continue
			}
			for i, result := range e.Results {
				key := batch[i].Invocation
				v := detail.Values[key]
				v.Size = len(result.Output)
				if v.Size <= engine.PreviewLimit {
					v.Output = result.Output
				}
				detail.Values[key] = v
			}
		}
	}
	return detail, nil
}

// Never overwrite an authoritative completion with a stale heartbeat.
func applyProgress(nodes []engine.Node, updates []Progress) {
	for _, update := range updates {
		if update.ID < 1 || int(update.ID) > len(nodes) {
			continue
		}
		n := &nodes[update.ID-1]
		if n.Status != "dispatched" {
			continue
		}
		n.Timing, n.Status = &update.Timing, update.Status
		n.QueueUs = max(0, n.StartedAt-n.QueuedAt)
		n.DurationUs = max(0, n.EndedAt-n.StartedAt)
	}
}
