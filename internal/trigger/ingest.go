package trigger

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"nebula/internal/orchestration"
	"nebula/internal/postgres"
)

var (
	ErrEventID   = errors.New("event ID already used for different content")
	ErrEvent     = errors.New("invalid source event")
	ErrEventSize = errors.New("event exceeds the source byte limit")
	ErrSaturated = errors.New("source capacity reached")
	ErrPaused    = errors.New("source paused")
)

type Limits struct {
	Events int
	Bytes  int64
}

// Event is the normalized, shared input to all matching subscriptions.
// The producer ID lives outside the decoder's control.
type Event struct {
	Type   string          `json:"type"`
	Data   json.RawMessage `json:"data"`
	signal *routedSignal
}

type Receipt struct {
	ReceiptID string `json:"receiptId"`
	Status    string `json:"status"`
	Signaled  bool   `json:"-"` // wake hint, never part of the producer response
}

// Decode runs at most once per intake, outside the writer transaction. The
// common external JSON case needs neither a project load nor a VM.
func (s *Store) Decode(ctx context.Context, src Source, raw json.RawMessage) (Event, error) {
	var e Event
	if src.Dynamic {
		select {
		case s.normalizers <- struct{}{}:
			defer func() { <-s.normalizers }()
		default:
			return e, ErrSaturated
		}
		config, err := s.program(ctx, src.config)
		if err != nil {
			return e, err
		}
		raw, err = config.NormalizeSource(ctx, src.Name, raw)
		if err != nil {
			if ctx.Err() != nil {
				return e, ctx.Err()
			}
			return e, fmt.Errorf("%w: %v", ErrEvent, err)
		}
		if raw == nil && src.Kind == "webhook" {
			return e, nil // deliberately ignored, still acknowledge the delivery
		}
	}
	if json.Unmarshal(raw, &e) != nil || len(e.Data) == 0 || !src.accepts(e.Type) {
		return Event{}, ErrEvent
	}
	if route, ok := src.Signals[e.Type]; ok {
		signal, err := decodeSignal(route, e.Data)
		if err != nil {
			return Event{}, err
		}
		e.signal = signal
	}
	return e, nil
}

// Ingest takes authenticated, compact JSON.
func (s *Store) Ingest(ctx context.Context, src Source, key string, raw json.RawMessage, limits Limits) (Receipt, error) {
	return s.ingest(ctx, src, key, raw, nil, limits)
}

// WebhookInput selects the event and allowlisted headers from a request.
type WebhookInput func(orchestration.SourceSpec) (json.RawMessage, error)

// IngestWebhook takes a delivery authenticated and identified by the current
// source. For retries, only the digest comparison uses the original selection.
func (s *Store) IngestWebhook(ctx context.Context, src Source, key string, input WebhookInput, limits Limits) (Receipt, error) {
	return s.ingest(ctx, src, key, nil, input, limits)
}

// Deduplicate before invoking a potentially republished decoder. The second
// check under the write lock resolves races between producers and retention.
func (s *Store) ingest(ctx context.Context, src Source, key string, raw json.RawMessage, input WebhookInput, limits Limits) (Receipt, error) {
	if strings.TrimSpace(key) == "" || len(key) > 256 || !utf8.ValidString(key) ||
		postgres.IsDB(s.db) && strings.ContainsRune(key, 0) {
		return Receipt{}, ErrEvent
	}
	var known, config string
	if input != nil || src.Dynamic && !src.Paused {
		err := s.db.QueryRowContext(ctx, `SELECT receipt,config FROM source_events WHERE source_id=? AND event_id=?`,
			src.ID, key).Scan(&known, &config)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Receipt{}, err
		}
	}
	var inputErr error
	if input != nil {
		selection := src.SourceSpec
		if known != "" && config != src.config {
			// Old specs may omit project and any unselected header fields.
			var spec []byte
			if err := s.db.QueryRowContext(ctx, `SELECT spec FROM trigger_configs WHERE hash=?`, config).Scan(&spec); err != nil {
				return Receipt{}, err
			}
			var original orchestration.SourceSpec
			if err := json.Unmarshal(spec, &original); err != nil {
				return Receipt{}, err
			}
			selection = original
		}
		raw, inputErr = input(selection)
		if inputErr != nil && known == "" {
			return Receipt{}, inputErr
		}
	}
	// Preserve the original json.Marshal bytes for receipt digests and
	// pending payloads. Decode sees compact UTF-8 for signal size checks.
	encoded := raw
	if src.Kind == "external" && bytes.ContainsAny(raw, "<>&\u2028\u2029") {
		var escaped bytes.Buffer
		json.HTMLEscape(&escaped, raw)
		encoded = escaped.Bytes()
	}
	digest := hash(encoded)
	var event Event
	var decodeErr error
	if known == "" && !src.Paused {
		// Avoid starting a VM for a full source. Still check for a committed
		// receipt under the version fence.
		if src.Pending >= limits.Events || src.PendingBytes >= limits.Bytes {
			decodeErr = ErrSaturated
		} else {
			event, decodeErr = s.Decode(ctx, src, raw)
		}
	}
	var payload []byte
	if event.Type != "" {
		if !src.Dynamic {
			// External envelopes are already compacted to {type,data}.
			payload = encoded
		} else {
			var err error
			payload, err = json.Marshal(event)
			if err != nil {
				return Receipt{}, err
			}
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Receipt{}, err
	}
	defer tx.Rollback()
	var paused bool
	var pending int
	var size int64
	err = tx.QueryRowContext(ctx, `SELECT paused,pending,pending_bytes FROM event_sources WHERE id=? AND version=?`,
		src.ID, src.Version).Scan(&paused, &pending, &size)
	if errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, ErrConflict
	}
	if err != nil {
		return Receipt{}, err
	}
	var prior, previous string
	err = tx.QueryRowContext(ctx, `SELECT receipt,digest FROM source_events WHERE source_id=? AND event_id=?`,
		src.ID, key).Scan(&prior, &previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, err
	}
	if known != "" && prior != known { // expired or replaced; retry with a fresh projection and decoder
		return Receipt{}, ErrConflict
	}
	if err == nil {
		if inputErr != nil || previous != digest {
			return Receipt{}, ErrEventID
		}
		if _, err := tx.ExecContext(ctx, `UPDATE source_events SET duplicates=duplicates+1 WHERE receipt=?`, prior); err != nil {
			return Receipt{}, err
		}
		if err := tx.Commit(); err != nil {
			return Receipt{}, err
		}
		return Receipt{ReceiptID: prior, Status: "duplicate"}, nil
	}
	if paused {
		return Receipt{}, ErrPaused
	}
	if decodeErr != nil {
		return Receipt{}, decodeErr
	}
	if int64(len(payload)) > limits.Bytes {
		return Receipt{}, ErrEventSize
	}
	if pending >= limits.Events || int64(len(payload)) > limits.Bytes-size {
		return Receipt{}, ErrSaturated
	}
	at := time.Now().UnixMicro()
	var receipt string
	var signaled bool
	if signal := event.signal; signal != nil {
		receipt = signal.message.ID
		signaled, err = signal.enqueue(ctx, tx, src.Project, at)
		if err != nil {
			return Receipt{}, err
		}
	} else {
		receipt = id("rcpt_")
	}
	count, retain, err := s.route(ctx, tx, src, receipt, event.Type, at)
	if err != nil {
		return Receipt{}, err
	}
	charge := 0
	if count > 0 {
		charge = 1
	} else {
		payload = nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO source_events
		(receipt,source_id,event_id,digest,config,version,received,type,remaining,retain,bytes,payload)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, receipt, src.ID, key, digest, src.config, src.Version, at,
		event.Type, count, retain, len(payload), payload)
	if err != nil {
		return Receipt{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE event_sources SET last_received=?,pending=pending+?,pending_bytes=pending_bytes+? WHERE id=?`,
		at, charge, len(payload), src.ID)
	if err != nil {
		return Receipt{}, err
	}
	if err := tx.Commit(); err != nil {
		return Receipt{}, err
	}
	if count > 0 {
		s.Wake()
	}
	return Receipt{ReceiptID: receipt, Status: "accepted", Signaled: signaled}, nil
}

// Allocate independent delivery fences without copying the event into each
// row. Pin each target's current revision right here.
func (s *Store) route(ctx context.Context, tx *sql.Tx, src Source, receipt, event string, at int64) (int64, bool, error) {
	if event == "" {
		return 0, false, nil
	}
	const insert = `INSERT INTO source_routes(delivery,receipt,trigger_id,retain) SELECT `
	const subscriptions = `,?,t.id,b.retain
		FROM source_subscriptions b JOIN triggers t ON t.id=b.trigger_id
		WHERE b.source_id=? AND b.event=? AND t.paused=0`
	const deliveries = `INSERT INTO trigger_deliveries
		(id,trigger_id,version,project,config,revision,received,dedupe)
		SELECT r.delivery,t.id,t.version,t.project,t.config,coalesce(nullif(t.revision,''),p.current),?,?
		FROM source_routes r JOIN triggers t ON t.id=r.trigger_id
		JOIN pipelines p ON p.project=t.project AND p.pipeline=t.pipeline
		WHERE r.receipt=? ORDER BY t.name`
	query := insert + `'evt_'||lower(hex(randomblob(16)))` + subscriptions
	fanout := deliveries
	if postgres.IsDB(s.db) {
		query = insert + postgresDeliveryID + subscriptions
		// Subscriptions share a receipt timestamp. Assign their queue positions
		// in the same byte order regardless of the database locale.
		fanout = deliveries + ` COLLATE "C"`
	}
	routes, err := tx.ExecContext(ctx, query, receipt, src.ID, event)
	if err != nil {
		return 0, false, err
	}
	n, err := routes.RowsAffected()
	if err != nil || n == 0 {
		return n, false, err
	}
	// Each delivery ID identifies exactly one pinned subscription.
	res, err := tx.ExecContext(ctx, fanout, at, "source:"+receipt, receipt)
	if err != nil {
		return 0, false, err
	}
	count, err := res.RowsAffected()
	if err != nil || count != n {
		return 0, false, ErrConflict
	}
	var retain bool
	err = tx.QueryRowContext(ctx, `SELECT max(retain) FROM source_routes WHERE receipt=?`, receipt).Scan(&retain)
	return count, retain, err
}
