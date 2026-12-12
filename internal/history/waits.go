package history

import (
	"context"
	"encoding/json"

	"nebula/internal/engine"
)

type OpenSignal struct {
	engine.SignalWait
	ReceivedAt int64 `json:"receivedAt,omitempty"`
}

// Only a dispatch at the journal tail proves a missing result without
// replaying earlier decisions. A ready or queued attempt has no authority
// to execute. The absence of this sample says nothing about older attempts.
type Dispatch struct {
	Invocation engine.ID `json:"invocation"`
	Attempt    int       `json:"attempt"`
	Agent      string    `json:"agent,omitempty"`
}

type WaitState struct {
	WakeAt        int64        `json:"wakeAt,omitempty"`
	Signals       []OpenSignal `json:"signals,omitempty"`
	MoreSignals   bool         `json:"moreSignals,omitempty"`
	ChildReady    bool         `json:"childReady,omitempty"`
	Indeterminate *Dispatch    `json:"indeterminate,omitempty"`
}

// Waits reads one batch of visible runs. The journal's wakeAt is the next
// sleep, retry or signal deadline. wakeups.ready can move in either direction
// on receipt, child completion or service backoff. Only registered, open
// signals have a ready time; seek them in delivery order via signal_active.
func (s *SQLite) Waits(ctx context.Context, statuses map[string]string) (map[string]WaitState, error) {
	if len(statuses) == 0 {
		return nil, nil
	}
	const limit = 8
	batch, err := json.Marshal(statuses)
	if err != nil {
		return nil, err
	}
	query := sqliteWaits
	if s.pg {
		query = postgresWaits
	}
	rows, err := s.readers.QueryContext(ctx, query, string(batch), limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := make(map[string]WaitState, len(statuses))
	for rows.Next() {
		var id string
		var w WaitState
		var signals, dispatch []byte
		if err := rows.Scan(&id, &w.WakeAt, &w.ChildReady, &signals, &dispatch); err != nil {
			return nil, err
		}
		if w.WakeAt == engine.ChildWake {
			w.WakeAt = 0
		}
		if err := json.Unmarshal(signals, &w.Signals); err != nil {
			return nil, err
		}
		if len(w.Signals) > limit {
			w.Signals, w.MoreSignals = w.Signals[:limit], true
		}
		if dispatch != nil {
			// Attempt and Authorization share invocation and number. Keep
			// scheduling options, input hashes and all other fields private.
			var a engine.Authorization
			if err := json.Unmarshal(dispatch, &a); err != nil {
				return nil, err
			}
			w.Indeterminate = &Dispatch{Invocation: a.Invocation, Attempt: a.Number, Agent: a.Agent}
		}
		states[id] = w
	}
	return states, rows.Err()
}

const sqliteWaits = `
	SELECT r.key,
		CASE WHEN r.value='waiting' THEN coalesce(json_extract(CAST(e.body AS TEXT),'$.wakeAt'),0) ELSE 0 END,
		EXISTS (SELECT 1 FROM child_runs WHERE parent=r.key AND ended<>0 AND delivered=0),
		(SELECT json_group_array(json_object(
			'invocation',invocation,'name',name,'key',key,'deadline',deadline,'receivedAt',received))
		 FROM (SELECT invocation,name,key,deadline,CASE WHEN received<deadline THEN received END AS received FROM signals
			WHERE run=r.key AND closed=0 AND ready IS NOT NULL
			ORDER BY ready,invocation LIMIT ?2)),
		CASE WHEN r.value='interrupted' THEN
			CASE json_extract(CAST(e.body AS TEXT),'$.kind')
			WHEN 'authorized' THEN json_extract(CAST(e.body AS TEXT),'$.authorizations[0]')
			WHEN 'dispatched' THEN json_extract(CAST(e.body AS TEXT),'$.attempts[0]')
			WHEN 'fired' THEN CASE WHEN NOT coalesce(json_extract(CAST(e.body AS TEXT),'$.queued'),0)
				THEN json_extract(CAST(e.body AS TEXT),'$.attempts[0]') END
			END
		END
	FROM json_each(?1) r CROSS JOIN events e
	WHERE e.run=r.key AND e.seq=(SELECT max(seq) FROM events WHERE run=r.key)`

const postgresWaits = `
	SELECT r.key,
		CASE WHEN r.value='waiting' THEN coalesce(CAST(event->>'wakeAt' AS BIGINT),0) ELSE 0 END,
		EXISTS (SELECT 1 FROM child_runs WHERE parent=r.key AND ended<>0 AND delivered=0),
		(SELECT coalesce(json_agg(s),'[]') FROM (
			SELECT invocation,name,key,deadline,CASE WHEN received<deadline THEN received END AS "receivedAt"
			FROM signals WHERE run=r.key AND closed=0 AND ready IS NOT NULL
			ORDER BY ready,invocation LIMIT ?2
		) s),
		CASE WHEN r.value='interrupted' THEN
			CASE event->>'kind'
			WHEN 'authorized' THEN event#>'{authorizations,0}'
			WHEN 'dispatched' THEN event#>'{attempts,0}'
			WHEN 'fired' THEN CASE WHEN event->>'queued' IS DISTINCT FROM 'true'
				THEN event#>'{attempts,0}' END
			END
		END
	FROM json_each_text(CAST(?1 AS json)) r CROSS JOIN LATERAL (
		SELECT CAST(convert_from(body,'UTF8') AS json) AS event
		FROM events WHERE run=r.key ORDER BY seq DESC LIMIT 1
	) e`
