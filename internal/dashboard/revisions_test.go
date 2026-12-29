package dashboard_test

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/dashboard"
	"nebula/internal/history"
	"nebula/internal/insights"
	"nebula/internal/runs"
)

func TestInsightsRevisionsHTTP(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "history.db")
	db, err := history.OpenAnalytics(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.ScanStats(ctx, insights.Query{To: 1}, func(insights.Projection) {}); err != nil {
		t.Fatal(err)
	}
	// Only indexed records exist. No events, catalog or current revision required.
	seed, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Close()
	if _, err := seed.ExecContext(ctx, `
		INSERT INTO execution_stats VALUES
		('first',10,'acme','ci','{"id":"first","startedAt":10,"revision":"a+b","status":"passed","steps":{"ci/test":{"count":1,"durations":[0]}}}'),
		('last',11,'acme','ci','{"id":"last","startedAt":11,"revision":"b","status":"failed","steps":{"ci/test":{"count":1}}}'),
		('other',11,'other','ci','{"id":"other","startedAt":11,"revision":"private"}'),
		('later',12,'acme','ci','{"id":"later","startedAt":12,"revision":"private"}')`); err != nil {
		t.Fatal(err)
	}
	api := &dashboard.Insights{Service: insights.Service{Store: db}}
	h := dashboard.CoordinatorHandler(runs.Service{Store: db}, path, func() uint64 { return 1 }, false, api)
	const query = "insights/revisions?project=acme&pipeline=ci&from=10&to=12"
	a := &dashboard.Access{All: true}
	raw := request(t, h, a, query+"&baseRevision=b&candidateRevision=a%2Bb", 200)
	var report insights.RevisionComparison
	if err := json.Unmarshal([]byte(raw), &report); err != nil || len(report.Revisions) != 2 ||
		report.Baseline.Latest != "last" || report.Candidate.Latest != "first" || len(report.Steps) != 1 ||
		report.Steps[0].Baseline.P50Us != nil || *report.Steps[0].Candidate.P50Us != 0 ||
		strings.Contains(raw, "private") || strings.Contains(raw, "durations") {
		t.Fatalf("revisions: %s (%v)", raw, err)
	}
	for _, invalid := range []string{
		"insights/revisions?project=acme", "insights/revisions?pipeline=ci",
		"insights/revisions?project=acme&pipeline=ci&from=20&to=10",
		query + "&baseRevision=b&candidateRevision=b",
	} {
		request(t, h, a, invalid, 400)
	}
	runner := dashboard.CoordinatorHandler(runs.Service{Store: db}, path, func() uint64 { return 1 }, true, api)
	request(t, runner, &dashboard.Access{}, query, 404)
	local := dashboard.WithInsights(runs.Service{Store: db}, path, api)
	request(t, local, a, query, 404)
	checks := 0
	a.Valid = func() bool {
		checks++
		return checks == 1
	}
	if body := request(t, h, a, query, 403); strings.Contains(body, "first") {
		t.Fatalf("history disclosed after revocation: %s", body)
	}
}
