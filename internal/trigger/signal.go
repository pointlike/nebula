package trigger

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/runs"
)

type routedSignal struct {
	pipeline string
	message  history.Signal
}

var ErrSignalPending = errors.New("signal target has not started yet")

// Decode only the three permitted fields, preserving numbers and JSON null
// in data. Neither the destination nor the receipt ID is producer-controlled.
func decodeSignal(route orchestration.SignalRoute, data json.RawMessage) (*routedSignal, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	if token, err := d.Token(); err != nil || token != json.Delim('{') || !utf8.Valid(data) {
		return nil, ErrEvent
	}
	m := history.Signal{Name: route.Signal, ID: id("rcpt_")}
	// Exactly three members plus the required-field checks in ValidateSignal
	// reject duplicate (even escaped) keys as well as missing ones.
	for range 3 {
		field, err := d.Token()
		if err != nil {
			return nil, ErrEvent
		}
		switch field {
		case "runId":
			err = d.Decode(&m.Run)
		case "key":
			err = d.Decode(&m.Key)
		case "data":
			err = d.Decode(&m.Data)
		default:
			return nil, ErrEvent
		}
		if err != nil {
			return nil, ErrEvent
		}
	}
	if d.More() {
		return nil, ErrEvent
	}
	if err := history.ValidateSignal(m); err != nil {
		return nil, signalError(err)
	}
	return &routedSignal{pipeline: route.Pipeline, message: m}, nil
}

// The authenticated source version is fenced and the receipt deduplicated
// before this point. Only an existing catalog run in the configured scope
// may receive the message, even when it hasn't registered its wait yet.
func (s *routedSignal) enqueue(ctx context.Context, tx *sql.Tx, project string, now int64) (bool, error) {
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM pipeline_runs WHERE run=? AND project=? AND pipeline=?`,
		s.message.Run, project, s.pipeline).Scan(new(int))
	if err != nil {
		return false, signalError(err)
	}
	duplicate, err := history.EnqueueSignal(ctx, tx, s.message, now)
	if errors.Is(err, runs.ErrNotFound) {
		// Admission publishes the catalog link and submission together,
		// before Started. A failed launch removes its submission.
		var pending bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM submissions WHERE run=?)`,
			s.message.Run).Scan(&pending); err != nil {
			return false, err
		}
		if pending {
			return false, ErrSignalPending
		}
	}
	return !duplicate && err == nil, signalError(err)
}

func signalError(err error) error {
	// Inbox limits are permanent for a run. A 429 would tell connectors
	// to keep retrying a message that cannot become admissible.
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, runs.ErrNotFound) || errors.Is(err, history.ErrSignalInvalid) ||
		errors.Is(err, history.ErrSignalLimit) || errors.Is(err, history.ErrSignalClosed) || errors.Is(err, history.ErrSignalConflict) {
		return ErrEvent
	}
	return err
}
