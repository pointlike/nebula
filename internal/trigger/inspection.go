package trigger

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"nebula/internal/orchestration"
	"nebula/internal/postgres"
	"nebula/internal/runs"
)

type Entry struct {
	Delivery
	Project   string          `json:"project"`
	Pipeline  string          `json:"pipeline"`
	Name      string          `json:"name"`
	Kind      string          `json:"kind"`
	Original  string          `json:"original,omitempty"`
	RunStatus string          `json:"runStatus,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	receipt   string
}

type EventRecord struct {
	ReceiptID  string                     `json:"receiptId"`
	ID         string                     `json:"id"`
	Type       string                     `json:"type"`
	Version    int64                      `json:"version"`
	ReceivedAt int64                      `json:"receivedAt"`
	SourceID   string                     `json:"sourceId"`
	Name       string                     `json:"name"`
	Project    string                     `json:"project"`
	Duplicates int                        `json:"duplicates"`
	Bytes      int64                      `json:"bytes"`
	Signal     *orchestration.SignalRoute `json:"signal,omitempty"`
	SignalRun  string                     `json:"signalRun,omitempty"`
	Retained   bool                       `json:"retained,omitempty"`
	Payload    json.RawMessage            `json:"payload,omitempty"`
}

type Trace struct {
	Event      *EventRecord `json:"event,omitempty"`
	Deliveries []Entry      `json:"deliveries"`
}

type Recent[T any] struct {
	Count  int `json:"count"`
	Latest *T  `json:"latest,omitempty"`
}

type Summary struct {
	Triggers map[string]*Recent[Entry]       `json:"triggers"`
	Sources  map[string]*Recent[EventRecord] `json:"sources"`
}

// Pin the journal snapshot and the interruption cutoff together. A heartbeat
// aging out during a search must not change its matches between reads.
type inspection struct {
	*sql.Tx
	pg     bool
	cutoff int64
}

func (s *Store) inspect(ctx context.Context) (*inspection, error) {
	tx, err := s.readers.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	return &inspection{tx, postgres.IsDB(s.db), runs.InterruptionCutoff()}, nil
}

// Summary counts just the last day using the two per-owner time indexes.
// Separate top-one seeks keep inactive owners' latest results visible without
// ranking their entire history or requiring a bind parameter per owner.
func (s *Store) Summary(ctx context.Context, now time.Time) (Summary, error) {
	out := Summary{make(map[string]*Recent[Entry]), make(map[string]*Recent[EventRecord])}
	tx, err := s.inspect(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
		SELECT t.id,0,(SELECT count(*) FROM trigger_deliveries
			WHERE trigger_id=t.id AND received>?1 AND received<=?2) FROM triggers t
		UNION ALL
		SELECT s.id,1,(SELECT count(*) FROM source_events
			WHERE source_id=s.id AND received>?1 AND received<=?2) FROM event_sources s`,
		now.Add(-24*time.Hour).UnixMicro(), now.UnixMicro())
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var source bool
		var count int
		if err := rows.Scan(&id, &source, &count); err != nil {
			return out, err
		}
		if source {
			out.Sources[id] = &Recent[EventRecord]{Count: count}
		} else {
			out.Triggers[id] = &Recent[Entry]{Count: count}
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	entries, err := tx.entries(ctx, false, `WHERE d.id IN (
		SELECT (SELECT id FROM trigger_deliveries WHERE trigger_id=t.id
			ORDER BY received DESC,rowid DESC LIMIT 1) FROM triggers t)`)
	if err != nil {
		return out, err
	}
	for i := range entries {
		out.Triggers[entries[i].TriggerID].Latest = &entries[i]
	}
	events, err := tx.events(ctx, false, `WHERE e.receipt IN (
		SELECT (SELECT receipt FROM source_events WHERE source_id=s.id
			ORDER BY received DESC,receipt LIMIT 1) FROM event_sources s)`)
	if err != nil {
		return out, err
	}
	for i := range events {
		out.Sources[events[i].SourceID].Latest = &events[i]
	}
	return out, nil
}

func (s *Store) EventTrace(ctx context.Context, receipt string) (Trace, error) {
	var trace Trace
	tx, err := s.inspect(ctx)
	if err != nil {
		return trace, err
	}
	defer tx.Rollback()
	events, err := tx.events(ctx, true, `WHERE e.receipt=?`, receipt)
	if err != nil {
		return trace, err
	}
	if len(events) == 0 {
		return trace, sql.ErrNoRows
	}
	trace.Event = &events[0]
	// Send one shared event, not a private input per subscription. The
	// selected delivery loads its own admitted input on demand.
	trace.Deliveries, err = tx.entries(ctx, false, `WHERE r.receipt=? ORDER BY d.rowid`, receipt)
	return trace, err
}

func (s *Store) DeliveryTrace(ctx context.Context, id string) (Trace, error) {
	var trace Trace
	tx, err := s.inspect(ctx)
	if err != nil {
		return trace, err
	}
	defer tx.Rollback()
	trace.Deliveries, err = tx.entries(ctx, true, `WHERE d.id=?`, id)
	if err != nil {
		return trace, err
	}
	if len(trace.Deliveries) == 0 {
		return trace, sql.ErrNoRows
	}
	if receipt := trace.Deliveries[0].receipt; receipt != "" {
		events, err := tx.events(ctx, false, `WHERE e.receipt=?`, receipt)
		if err != nil {
			return trace, err
		}
		if len(events) != 0 {
			trace.Event = &events[0]
		}
	}
	return trace, nil
}

// An accepted delivery may predate the first journal event or outlive the
// run entirely. Never infer a successful execution from admission. Check the
// start and heartbeat only for runs without a terminal or waiting record.
const runStatus = `CASE WHEN d.run='' THEN '' ELSE coalesce(
	(SELECT status FROM run_endings WHERE run=d.run),
	CASE WHEN EXISTS (SELECT 1 FROM wakeups WHERE run=d.run) THEN 'waiting'
		WHEN EXISTS (SELECT 1 FROM activity WHERE run=d.run AND at>=:cutoff) THEN 'running'
		ELSE (SELECT CASE WHEN event_at<:cutoff THEN 'interrupted' ELSE 'running' END
			FROM event_headers WHERE run=d.run AND seq=1) END,
	'') END`

func (s *inspection) spec(alias string) string {
	if s.pg {
		return `convert_from(` + alias + `.spec,'UTF8')::json`
	}
	return `CAST(` + alias + `.spec AS TEXT)`
}

// Only delivery detail reads private launch parameters. Match the catalog
// parameters endpoint's root-run and target checks, and decode just the
// actual validated input, preserving JSON null and large integers.
func (s *inspection) entries(ctx context.Context, detail bool, where string, args ...any) ([]Entry, error) {
	spec := s.spec("c")
	params, payload := `NULL`, `NULL`
	if detail {
		params = `(SELECT p.parameters FROM pipeline_runs p WHERE d.status='submitted'
			AND p.run=d.run AND p.project=d.project AND p.pipeline=(` + spec + `->>'pipeline')
			AND p.revision=d.revision AND NOT EXISTS (SELECT 1 FROM child_runs WHERE child=p.run))`
		// During fan-out the shared event may still be needed by a sibling.
		// Only the selected route's immutable retention grant is relevant.
		keep := spec + `->>'keepPayload'`
		payload = `CASE WHEN r.retain=1 THEN
				(SELECT payload FROM source_events WHERE receipt=r.receipt AND retain=1)
			WHEN r.delivery IS NULL AND CAST((` + keep + `) AS TEXT) IN ('1','true') THEN d.payload END`
	}
	query := `SELECT ` + deliveryColumns + `,d.project,` + spec + `->>'name',` + spec + `->>'kind',` + spec + `->>'pipeline',
		coalesce(r.receipt,''),` + runStatus + `,` + params + `,` + payload + `
		FROM trigger_deliveries d JOIN trigger_configs c ON c.hash=d.config
		LEFT JOIN source_routes r ON r.delivery=d.id ` + where
	rows, err := s.QueryContext(ctx, query, append([]any{sql.Named("cutoff", s.cutoff)}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var data sql.RawBytes
		if err := rows.Scan(append(e.fields(), &e.Project, &e.Name, &e.Kind, &e.Pipeline,
			&e.receipt, &e.RunStatus, &data, (*[]byte)(&e.Payload))...); err != nil {
			return nil, err
		}
		if len(data) != 0 {
			var p struct {
				Input json.RawMessage `json:"input"`
			}
			if err := json.Unmarshal(data, &p); err != nil {
				return nil, err
			}
			e.Input = p.Input
		}
		// Legacy replay:<new> keys do not identify their original.
		if key, ok := strings.CutPrefix(e.Key, "replay:"); ok {
			if original, _, ok := strings.Cut(key, ":"); ok {
				e.Original = original
			}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Receipt IDs are coordinator-generated, but signal IDs are only unique
// within a run. Match the intake timestamp too, never message data.
const signalRun = `(SELECT m.run FROM signals m WHERE m.id=e.receipt AND m.received=e.received LIMIT 1)`

// Resolve the receipt's original signal destination, even after republish.
func signalRoute(pg bool) string {
	if pg {
		return `(convert_from(sc.spec,'UTF8')::json->'signals'->e.type)`
	}
	return `json_extract(CAST(sc.spec AS TEXT),'$.signals."'||e.type||'"')`
}

// For project-less legacy configurations, try the surviving source, route,
// then signal. A deleted, ignored legacy event may have no remaining link.
func (s *inspection) eventProject() string {
	return `coalesce(s.project,` + s.spec("sc") + `->>'project',
		(SELECT d.project FROM source_routes r JOIN trigger_deliveries d ON d.id=r.delivery
			WHERE r.receipt=e.receipt LIMIT 1),
		(SELECT p.project FROM pipeline_runs p WHERE p.run=` + signalRun + `),'')`
}

const eventJoins = ` JOIN trigger_configs sc ON sc.hash=e.config LEFT JOIN event_sources s ON s.id=e.source_id `

func (s *inspection) events(ctx context.Context, detail bool, where string, args ...any) ([]EventRecord, error) {
	payload := `NULL`
	if detail {
		payload = `CASE WHEN e.retain=1 THEN e.payload END`
	}
	rows, err := s.QueryContext(ctx, `SELECT e.receipt,e.event_id,e.type,e.version,e.received,e.source_id,
		`+s.spec("sc")+`->>'name',`+s.eventProject()+`,e.duplicates,e.bytes,`+signalRoute(s.pg)+`,
		coalesce(`+signalRun+`,''),e.retain,`+payload+`
		FROM source_events e`+eventJoins+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EventRecord
	for rows.Next() {
		var e EventRecord
		var route sql.RawBytes
		if err := rows.Scan(&e.ReceiptID, &e.ID, &e.Type, &e.Version, &e.ReceivedAt, &e.SourceID,
			&e.Name, &e.Project, &e.Duplicates, &e.Bytes, &route, &e.SignalRun, &e.Retained, (*[]byte)(&e.Payload)); err != nil {
			return nil, err
		}
		if route != nil {
			if err := json.Unmarshal(route, &e.Signal); err != nil {
				return nil, err
			}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
