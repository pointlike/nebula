package maintenance

// All members inherit the root's policy, but a child can finish later (e.g.
// cancellation). Stop at an active or too recent member; excludePartialTrees
// will discard the rest of that tree. Closed reservations with no journal
// or launch failure also need a retirement fence and catalog cleanup.
const treeRoots = `
	INSERT INTO prune_terminals(run,seq,ended)
	SELECT child,-1,ended FROM child_runs c WHERE delivered=1 AND ended>0 AND status IN ('failed','canceled')
		AND NOT EXISTS (SELECT 1 FROM events WHERE run=c.child)
		AND NOT EXISTS (SELECT 1 FROM launch_failures WHERE run=c.child);
	UPDATE prune_plan SET root=run WHERE run IN (SELECT parent FROM child_runs)`

const expandTrees = `
	WITH RECURSIVE tree(run,whole,logs,previews,root) AS (
		SELECT * FROM prune_plan WHERE root IS NOT NULL
		UNION ALL
		SELECT c.child,p.whole,p.logs,p.previews,p.root
		FROM tree p CROSS JOIN child_runs c CROSS JOIN prune_terminals t
		WHERE c.parent=p.run AND t.run=c.child AND c.delivered=1 AND c.ended>0 AND (t.seq=0 OR c.ended=t.ended)
		AND CASE WHEN p.whole THEN t.ended<?1 AND c.ended<?1 ELSE
			(NOT p.logs OR t.ended<?2 AND c.ended<?2) AND (NOT p.previews OR t.ended<?3 AND c.ended<?3) END
	)
	INSERT INTO prune_plan SELECT * FROM tree WHERE run<>root`

// For optional data, retain even the members with no payload for the safety
// checks, but don't rescan journals when the entire tree has nothing to drop.
const skipEmptyTrees = `DELETE FROM prune_plan WHERE root IS NOT NULL AND NOT whole AND root NOT IN (
	SELECT root FROM prune_plan p WHERE root IS NOT NULL AND NOT whole AND (
		logs AND EXISTS (SELECT 1 FROM logs WHERE run=p.run)
		OR previews AND EXISTS (SELECT 1 FROM previews WHERE run=p.run)))`

// Run after the ordinary per-run guards, both while planning and under the
// writer lock. Any gap leaves either a missing root or a missing direct child
// of a surviving member. The uncorrelated IN set is built before deletion.
func excludePartialTrees(table string) string {
	return `DELETE FROM ` + table + ` WHERE root IN (
		SELECT p.root FROM ` + table + ` p WHERE p.root IS NOT NULL AND (
			NOT EXISTS (SELECT 1 FROM ` + table + ` WHERE run=p.root)
			OR EXISTS (SELECT 1 FROM child_runs c WHERE c.parent=p.run AND
				(c.delivered<>1 OR NOT EXISTS (SELECT 1 FROM ` + table + ` WHERE run=c.child AND root=p.root)))
		))`
}

// Page by root, using the same writer budget as writePage. A single oversized
// tree gets one transaction, even if its IDs span many ordinary run pages.
const treeWritePage = `WITH page AS MATERIALIZED (
		SELECT coalesce(p.root,p.run) AS id,count(*) AS runs,sum(CASE WHEN t.seq>0 THEN t.seq ELSE 0 END) AS events
		FROM prune_plan p CROSS JOIN prune_terminals t
		WHERE t.run=p.run AND coalesce(p.root,p.run)>?1 GROUP BY id ORDER BY id LIMIT 128
	), budget AS (
		SELECT id,sum(runs) OVER w AS n,sum(events) OVER w AS events,row_number() OVER w AS pos
		FROM page WINDOW w AS (ORDER BY id)
	)
	SELECT coalesce(max(id),'') FROM budget WHERE (n<=128 AND events<=4096) OR pos=1`
