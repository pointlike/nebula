package history

import (
	"context"
	"database/sql"
	"errors"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

// Ancestors walks from a child to its owning root in one snapshot, without
// reading journal entries, siblings, progress counters or related runs.
func (s *Store) Ancestors(ctx context.Context, child string) ([]string, error) {
	rows, err := s.readers.QueryContext(ctx, `WITH RECURSIVE chain(id,depth) AS (
		SELECT parent,1 FROM child_runs WHERE child=?
		UNION ALL SELECT c.parent,depth+1 FROM chain JOIN child_runs c ON c.child=chain.id WHERE depth<?
	) SELECT id FROM chain ORDER BY depth`, child, engine.MaxChildDepth)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var parents []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		parents = append(parents, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(parents) == 0 || engine.IsChildID(parents[len(parents)-1]) {
		return nil, engine.ErrDiverged
	}
	return parents, nil
}

type LineageQuery struct {
	ID        string
	After     int // exclusive parent invocation, not a row offset
	Limit     int
	Scope     *runs.Scope
	Artifacts bool
}

// A RunLink is a summary, never a recovery record. Only expanded links carry
// a page. An invocation identifies the edge at the parent, in either direction.
type RunLink struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Phase       string `json:"phase,omitempty"`
	Invocation  int    `json:"invocation,omitempty"`
	HasChildren bool   `json:"hasChildren,omitempty"`
	*Lineage
}

type Lineage struct {
	Parent    *RunLink     `json:"parent,omitempty"`
	Children  []RunLink    `json:"children"`
	Total     int          `json:"total"`
	Completed int          `json:"completed"`
	Next      int          `json:"next,omitempty"`
	Related   []RelatedRun `json:"related,omitempty"`
}

type RelatedRun struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// Apply visibility before both counts and cursor selection. In particular,
// a completion trigger can lead to a different pipeline from the selected run.
func (s *Store) lineageFilter(scope *runs.Scope) (func(string) string, []any) {
	filter, args := s.scopeSQL(scope)
	return func(id string) string {
		if scope == nil {
			return ""
		}
		grant := `EXISTS (SELECT 1 FROM pipeline_runs WHERE run=` + id + filter + `)`
		if id == "child" {
			// A request belongs to the visible parent before admission gives
			// the child its own catalog row. Never widen visibility for a
			// run with an existing identity or standalone history.
			grant += ` OR NOT EXISTS (
				SELECT 1 FROM pipeline_runs WHERE run=child
				UNION ALL SELECT 1 FROM events WHERE run=child AND seq=1
				UNION ALL SELECT 1 FROM launch_failures WHERE run=child)`
		}
		return ` AND (` + grant + `)`
	}, args
}

// Lineage reads one generation in one snapshot. Only the bounded page
// needs journal lookups. A child can be durable before its first event, and
// completion does not depend on the parent having consumed its result.
func (s *Store) Lineage(ctx context.Context, q LineageQuery) (RunLink, error) {
	if q.Limit < 1 || q.Limit > 200 || q.After < 0 {
		return RunLink{}, errors.New("invalid lineage window")
	}
	tx, err := s.readers.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return RunLink{}, err
	}
	defer tx.Rollback()
	visible, args := s.lineageFilter(q.Scope)
	args = append(args, sql.Named("id", q.ID))
	var page Lineage
	var triggers bool
	// Count pending requests via child_pending. Neither count needs to walk
	// the input/output-bearing table in an unscoped history.
	check := `EXISTS (SELECT 1 FROM sqlite_schema WHERE name='trigger_deliveries')`
	if s.pg {
		check = `to_regclass('trigger_deliveries') IS NOT NULL`
	}
	var pending int
	err = tx.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM child_runs WHERE parent=:id`+visible("child")+`),
		(SELECT count(*) FROM child_runs WHERE parent=:id AND ended=0`+visible("child")+`),
		`+check, args...).Scan(&page.Total, &pending, &triggers)
	if err != nil {
		return RunLink{}, err
	}
	page.Completed = page.Total - pending
	page.Children = make([]RunLink, 0, min(page.Total, q.Limit))
	// Seek into the parent's primary key before joining summaries. The
	// unique child key resolves the one incoming edge, even for nested runs.
	rows, err := tx.QueryContext(ctx, `
		WITH children AS (
			SELECT child,invocation FROM child_runs
			WHERE parent=:id AND invocation>:after`+visible("child")+`
			ORDER BY invocation LIMIT :limit
		), links(role,id,invocation) AS (
			SELECT 'self',:id,0 WHERE TRUE`+visible(":id")+`
			UNION ALL SELECT 'parent',parent,invocation FROM child_runs WHERE child=:id`+visible("parent")+`
			UNION ALL SELECT 'child',child,invocation FROM children
		)
		SELECT l.role,l.id,l.invocation,
			coalesce(c.name,(SELECT root_name FROM event_headers WHERE run=l.id AND seq=2),
				(SELECT pipeline FROM pipeline_runs WHERE run=l.id),''),
			coalesce(nullif(c.status,''), CASE last.kind
				WHEN 'canceled' THEN 'canceled'
				WHEN 'finished' THEN CASE WHEN last.failed THEN 'failed' ELSE 'passed' END
				WHEN 'waiting' THEN 'waiting'
				ELSE CASE
					WHEN f.run IS NOT NULL THEN 'failed'
					WHEN last.run IS NULL THEN 'pending'
					WHEN coalesce(a.at,0)<:cutoff AND first.event_at<:cutoff THEN 'interrupted'
					ELSE 'running' END
			END),
			l.role='child' AND EXISTS (SELECT 1 FROM child_runs WHERE parent=l.id`+visible("child")+`)
		FROM links l
		LEFT JOIN child_runs c ON c.child=l.id
		LEFT JOIN launch_failures f ON f.run=l.id
		LEFT JOIN event_headers first ON first.run=l.id AND first.seq=1
		LEFT JOIN event_headers last ON last.run=l.id AND last.seq=(SELECT max(seq) FROM events WHERE run=l.id)
		LEFT JOIN activity a ON a.run=l.id
		WHERE first.run IS NOT NULL OR f.run IS NOT NULL OR c.child IS NOT NULL
		ORDER BY l.invocation`, append(args, sql.Named("after", q.After), sql.Named("limit", q.Limit+1),
		sql.Named("cutoff", runs.InterruptionCutoff()))...)
	if err != nil {
		return RunLink{}, err
	}
	defer rows.Close()
	var root RunLink
	for rows.Next() {
		var role string
		var link RunLink
		if err := rows.Scan(&role, &link.ID, &link.Invocation, &link.Name, &link.Status, &link.HasChildren); err != nil {
			return RunLink{}, err
		}
		switch role {
		case "self":
			root = link
		case "parent":
			page.Parent = &link
		case "child":
			if len(page.Children) == q.Limit {
				page.Next = page.Children[q.Limit-1].Invocation
			} else {
				page.Children = append(page.Children, link)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return RunLink{}, err
	}
	if root.ID == "" {
		return RunLink{}, runs.ErrNotFound
	}
	page.Related, err = s.relatedRuns(ctx, tx, triggers, q.Artifacts, visible("edge.id"), args)
	if err != nil {
		return RunLink{}, err
	}
	root.Lineage = &page
	return root, nil
}
