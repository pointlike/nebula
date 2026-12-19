package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"

	"nebula/internal/engine"
)

// LoadReadOnly reads a local journal and its private checkpoints from one
// snapshot, without opening a writer, installing schema or claiming the run.
// The adapter can identify a run input digest in its definition; if the exact
// bytes are still available, the started event carries them in Input.
func LoadReadOnly(ctx context.Context, path, id string, inputDigest func(string) string) ([]engine.Event, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	before, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, errors.New("expected a local history database")
	}

	// Even mode=ro creates WAL sidecars for a cleanly closed WAL database.
	// Never ignore a live WAL. For a quiescent file use immutable, and reject
	// the read if a writer changed the main file during the snapshot.
	file := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	dsn := file.String() + "?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)"
	_, walErr := os.Stat(abs + "-wal")
	immutable := errors.Is(walErr, os.ErrNotExist)
	switch {
	case immutable:
		if _, err := os.Stat(abs + "-journal"); !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("cannot ignore a rollback journal")
		}
		dsn += "&immutable=1"
	case walErr != nil:
		return nil, walErr
	default:
		// SQLite would otherwise create and populate a missing WAL index.
		if _, err := os.Stat(abs + "-shm"); err != nil {
			return nil, errors.New("missing or unreadable WAL index")
		}
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	events, err := loadEvents(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if len(events) > 0 && inputDigest != nil {
		if want := inputDigest(events[0].Definition); want != "" {
			events[0].Input = recordedInput(ctx, tx, id, events, want)
		}
	}
	if immutable {
		after, err := os.Stat(abs)
		if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
			return nil, engine.ErrConflict
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

// Root inputs are transient. Catalog launches and portable snapshots can
// retain them. A step preview is also usable if both full digests agree.
// These sources are optional; never guess from the shape of a step argument.
func recordedInput(ctx context.Context, tx *sql.Tx, id string, events []engine.Event, want string) json.RawMessage {
	var data []byte
	var snapshot struct{ Input string }
	if b := events[0].ResumeData; len(b) != 0 && json.Unmarshal(b, &snapshot) == nil &&
		json.Valid([]byte(snapshot.Input)) && hash([]byte(snapshot.Input)) == want {
		return json.RawMessage(snapshot.Input)
	}
	var params struct{ Input json.RawMessage }
	if tx.QueryRowContext(ctx, `SELECT parameters FROM pipeline_runs WHERE run=?`, id).Scan(&data) == nil &&
		json.Unmarshal(data, &params) == nil && len(params.Input) != 0 && hash(params.Input) == want {
		return params.Input
	}
	if events[len(events)-1].Kind == engine.Waiting {
		var wake struct{ Input string }
		if tx.QueryRowContext(ctx, `SELECT metadata FROM wakeups WHERE run=? AND seq=?`, id, len(events)).Scan(&data) == nil &&
			json.Unmarshal(data, &wake) == nil && json.Valid([]byte(wake.Input)) && hash([]byte(wake.Input)) == want {
			return json.RawMessage(wake.Input)
		}
	}
	for i := range events {
		for j, a := range events[i].StepCommands() {
			if a.Number != 1 || a.InputHash != want {
				continue
			}
			// Previews are opt-in per run. Fetch at most one matching batch.
			var p previews
			if tx.QueryRowContext(ctx, `SELECT value FROM previews WHERE run=? AND seq=?`, id, i+1).Scan(&data) == nil &&
				json.Unmarshal(data, &p) == nil && j < len(p.Inputs) {
				if b := p.Inputs[j]; len(b) <= engine.PreviewLimit && json.Valid(b) && hash(b) == want {
					return b
				}
			}
			return nil
		}
	}
	return nil
}
