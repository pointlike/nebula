package trigger

import (
	"context"
	"time"

	"nebula/internal/postgres"
)

// A source page is paged by receipt, not by delivery. Only the detail
// endpoint needs delivery metadata or retained JSON.
type ReceiptRow struct {
	ReceiptID  string         `json:"receiptId"`
	ID         string         `json:"id"`
	SourceID   string         `json:"sourceId"`
	Type       string         `json:"type"`
	ReceivedAt int64          `json:"receivedAt"`
	Signal     bool           `json:"signal,omitempty"`
	Outcomes   map[string]int `json:"outcomes"`
}

// Receipts returns one extra row to indicate another page. The inventory
// metric drills into the last 24h across sources; a single source can page
// through its entire retained history.
func (s *Store) Receipts(ctx context.Context, source, project string, page int) ([]ReceiptRow, error) {
	offset := int64(max(1, page)-1) * pageSize
	where := "e.source_id=?"
	args := []any{source}
	if source == "" {
		now := time.Now()
		where = "e.received>? AND e.received<=?"
		args = []any{now.Add(-24 * time.Hour).UnixMicro(), now.UnixMicro()}
	}
	if project != "" {
		where += " AND s.project=?"
		args = append(args, project)
	}
	// The receipt's original configuration identifies signal routes, even
	// when there was no subscription and no payload was retained.
	signal := signalRoute(postgres.IsDB(s.db))
	rows, err := s.readers.QueryContext(ctx, `WITH page AS (
		SELECT e.receipt,e.source_id,e.event_id,e.type,e.received,e.config
		FROM source_events e JOIN event_sources s ON s.id=e.source_id
		WHERE `+where+` ORDER BY e.received DESC,e.receipt LIMIT ? OFFSET ?
	), outcomes AS (
		SELECT r.receipt,d.status,count(*) AS n FROM page e
		JOIN source_routes r ON r.receipt=e.receipt JOIN trigger_deliveries d ON d.id=r.delivery
		GROUP BY r.receipt,d.status
	)
	SELECT e.receipt,e.source_id,e.event_id,e.type,e.received,`+signal+` IS NOT NULL,coalesce(o.status,''),coalesce(o.n,0)
	FROM page e JOIN trigger_configs sc ON sc.hash=e.config LEFT JOIN outcomes o ON o.receipt=e.receipt
	ORDER BY e.received DESC,e.receipt`, append(args, pageSize+1, offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReceiptRow{}
	for rows.Next() {
		var item ReceiptRow
		var status string
		var n int
		if err := rows.Scan(&item.ReceiptID, &item.SourceID, &item.ID, &item.Type, &item.ReceivedAt, &item.Signal, &status, &n); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ReceiptID != item.ReceiptID {
			item.Outcomes = map[string]int{}
			out = append(out, item)
		}
		if n > 0 {
			out[len(out)-1].Outcomes[status] = n
		}
	}
	return out, rows.Err()
}
