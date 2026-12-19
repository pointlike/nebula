package trigger

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
)

const pageSize = 20

type ActivityQuery struct {
	Project, Pipeline, Trigger, Source string
	Deliveries                         bool
	Since, Until                       int64 // (since, until], Unix microseconds
	Status, Search                     string
	Page                               int
}

type ActivityRow struct {
	Event    *EventRecord `json:"event,omitempty"`
	Delivery *Entry       `json:"delivery,omitempty"`
	Status   string       `json:"status"`
}

type HistoryPage struct {
	Rows   []ActivityRow  `json:"rows"`
	Counts map[string]int `json:"counts"`
	Total  int            `json:"total"`
}

// Activity takes a single snapshot for facets, the page of keys, and at most
// two batch reads. A busy source can span several pages: load its receipt only
// once per page and never expand a match into sibling deliveries.
func (s *Store) Activity(ctx context.Context, q ActivityQuery) (HistoryPage, error) {
	out := HistoryPage{Rows: []ActivityRow{}}
	tx, err := s.inspect(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	window := q
	window.Status = ""
	keys, args := tx.activitySQL(window)
	// Count without sorting or materializing an unbounded activity window.
	var pending, invalid, filtered, submitted, signal, ignored int
	err = tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE status='pending'),
		count(*) FILTER (WHERE status='invalid'),count(*) FILTER (WHERE status='filtered'),
		count(*) FILTER (WHERE status='submitted'),count(*) FILTER (WHERE status='signal'),
		count(*) FILTER (WHERE status='ignored') FROM (`+keys+`) hits`, args...).
		Scan(&pending, &invalid, &filtered, &submitted, &signal, &ignored)
	if err != nil {
		return out, err
	}
	out.Counts = map[string]int{"pending": pending, "invalid": invalid, "filtered": filtered,
		"submitted": submitted, "signal": signal, "ignored": ignored}
	out.Total = pending + invalid + filtered + submitted + signal + ignored
	if q.Status != "" {
		out.Total = out.Counts[q.Status]
		keys, args = tx.activitySQL(q)
	}
	if out.Total == 0 {
		return out, nil
	}

	// Order the UNION directly so SQLite merges two time-index walks,
	// instead of building a temporary sort of the entire result.
	offset := min(max(q.Page-1, 0), (out.Total-1)/pageSize) * pageSize
	page := keys + ` ORDER BY received DESC,id LIMIT :limit OFFSET :offset`
	args = append(args, sql.Named("limit", pageSize), sql.Named("offset", offset))
	picks, err := tx.QueryContext(ctx, page, args...)
	if err != nil {
		return out, err
	}
	defer picks.Close()
	var deliveries, receipts []any
	positions := make(map[string]int)
	byReceipt := make(map[string][]int)
	link := func(id string, pos int) {
		if len(byReceipt[id]) == 0 {
			receipts = append(receipts, id)
		}
		byReceipt[id] = append(byReceipt[id], pos)
	}
	for picks.Next() {
		var id, status string
		var received int64
		if err := picks.Scan(&id, &status, &received); err != nil {
			return out, err
		}
		if status == "signal" || status == "ignored" {
			link(id, len(out.Rows))
		} else {
			positions[id] = len(out.Rows)
			deliveries = append(deliveries, id)
		}
		out.Rows = append(out.Rows, ActivityRow{Status: status})
	}
	if err := picks.Err(); err != nil {
		return out, err
	}
	if len(deliveries) > 0 {
		where := `WHERE d.id IN (?` + strings.Repeat(",?", len(deliveries)-1) + `)`
		list, err := tx.entries(ctx, false, where, deliveries...)
		if err != nil {
			return out, err
		}
		for i := range list {
			d := &list[i]
			out.Rows[positions[d.ID]].Delivery = d
			if d.receipt != "" {
				link(d.receipt, positions[d.ID])
			}
		}
	}
	if len(receipts) > 0 {
		where := `WHERE e.receipt IN (?` + strings.Repeat(",?", len(receipts)-1) + `)`
		list, err := tx.events(ctx, false, where, receipts...)
		if err != nil {
			return out, err
		}
		for i := range list {
			for _, j := range byReceipt[list[i].ReceiptID] {
				out.Rows[j].Event = &list[i]
			}
		}
	}
	return out, nil
}

// Without search or a source filter the delivery arm needs only its time
// index. Signals accompany subscriptions; ignored means no route at all.
// Both outcomes are pinned to the original source configuration, even if a
// run was pruned or its signal mapping changed in a later publication.
func (s *inspection) activitySQL(q ActivityQuery) (string, []any) {
	args := []any{sql.Named("since", q.Since), sql.Named("until", q.Until)}
	terms := strings.Fields(strings.ToLower(q.Search))
	from := ` FROM trigger_deliveries d`
	delivery := ` WHERE d.received>:since AND d.received<=:until`
	event := ` WHERE e.received>:since AND e.received<=:until`
	includeEvents := !q.Deliveries && q.Trigger == "" && q.Pipeline == ""
	if q.Project != "" {
		args = append(args, sql.Named("project", q.Project))
		delivery += ` AND d.project=:project`
		event += ` AND ` + s.eventProject() + `=:project`
	}
	if q.Trigger != "" {
		args = append(args, sql.Named("trigger", q.Trigger))
		delivery += ` AND d.trigger_id=:trigger`
	}
	prefix := ""
	// Extract the public fields once per immutable config rather than
	// repeatedly parsing a potentially large static input per delivery.
	if q.Pipeline != "" || len(terms) > 0 {
		spec := s.spec("cfg")
		prefix = `WITH pins AS MATERIALIZED (SELECT hash,` + spec + `->>'pipeline' AS pipeline,
			` + spec + `->>'name' AS name,` + spec + `->>'kind' AS kind FROM trigger_configs cfg) `
		from += ` JOIN pins c ON c.hash=d.config`
	}
	if q.Pipeline != "" {
		args = append(args, sql.Named("pipeline", q.Pipeline))
		delivery += ` AND c.pipeline=:pipeline`
	}
	if q.Source != "" {
		args = append(args, sql.Named("source", q.Source))
		from += ` JOIN source_routes r ON r.delivery=d.id JOIN source_events e ON e.receipt=r.receipt`
		delivery += ` AND e.source_id=:source AND e.received>:since AND e.received<=:until`
		event += ` AND e.source_id=:source`
	} else if len(terms) > 0 {
		from += ` LEFT JOIN source_routes r ON r.delivery=d.id LEFT JOIN source_events e ON e.receipt=r.receipt`
	}
	route := signalRoute(s.pg)
	switch q.Status {
	case "signal":
		delivery += ` AND FALSE`
		event += ` AND ` + route + ` IS NOT NULL`
	case "ignored":
		delivery += ` AND FALSE`
		event += ` AND ` + route + ` IS NULL`
	case "":
	default:
		includeEvents = false
		delivery += ` AND d.status=:status`
		args = append(args, sql.Named("status", q.Status))
	}
	dcols, ecols := "", ""
	if len(terms) > 0 {
		from += ` LEFT JOIN trigger_configs sc ON sc.hash=e.config`
		args = append(args, sql.Named("cutoff", s.cutoff))
		common := `e.receipt||' '||e.event_id||' '||e.type||' '||e.source_id||' '||
			(` + s.spec("sc") + `->>'name')||' '||(` + s.spec("sc") + `->>'kind')||' '||
			coalesce(` + s.spec("sc") + `->>'provider','')||CASE WHEN e.duplicates>0 THEN ' duplicate' ELSE '' END`
		dcols = `,coalesce(` + common + `,'')||' '||d.id||' '||d.trigger_id||' '||d.dedupe||' '||
			d.project||'/'||c.pipeline||' '||c.name||' '||c.kind||
			' v'||d.version||' '||d.status||' '||d.error||' '||d.revision||' '||d.run||' '||` + runStatus + `||
			CASE WHEN d.scheduled>0 THEN ' schedule' ELSE '' END||
			CASE WHEN d.duplicates>0 THEN ' duplicate' ELSE '' END AS searchable`
		ecols = `,` + common + `||' '||` + s.eventProject() + `||CASE WHEN ` + route + ` IS NULL THEN ' ignored no route' ELSE
			'/'||(` + route + `->>'pipeline')||' signal '||(` + route + `->>'name')||' '||(` + route + `->>'signal')||
			' '||coalesce(` + signalRun + `,'') END`
	}
	keys := `SELECT d.id,d.status,d.received AS received` + dcols + from + delivery
	if includeEvents {
		event += ` AND (` + route + ` IS NOT NULL OR NOT EXISTS (SELECT 1 FROM source_routes WHERE receipt=e.receipt))`
		keys += ` UNION ALL SELECT e.receipt,CASE WHEN ` + route + ` IS NOT NULL THEN 'signal' ELSE 'ignored' END,
			e.received` + ecols + ` FROM source_events e` + eventJoins + event
	}
	if len(terms) > 0 {
		// Literal substrings only. Producer IDs frequently contain SQL
		// wildcard characters. No predicate inspects payloads or inputs.
		match := `instr(lower(searchable),:`
		if s.pg {
			match = `strpos(lower(searchable),:`
		} else if strings.IndexFunc(q.Search, func(r rune) bool { return r >= 128 }) >= 0 {
			match = `instr(nebula_lower(searchable),:`
		}
		keys = `SELECT id,status,received FROM (` + keys + `) candidates WHERE TRUE`
		for i, term := range terms {
			name := "term" + strconv.Itoa(i)
			keys += ` AND ` + match + name + `)>0`
			args = append(args, sql.Named(name, term))
		}
	}
	return prefix + keys, args
}
