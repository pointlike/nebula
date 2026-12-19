package dashboard_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"nebula/internal/dashboard"
	"nebula/internal/engine"
	"nebula/internal/forecast"
	"nebula/internal/insights"
	"nebula/internal/runs"
)

func TestForecastBeforeWindowAndAfterAuthorization(t *testing.T) {
	db := scopedDB(t)
	start := time.Now().Add(-4 * time.Second).UnixMicro()
	appendEvents(t, db, "live",
		engine.Event{Kind: engine.Started, At: start},
		engine.Event{Kind: engine.Ready, At: start, Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 1, Kind: "pipeline", Name: "release"},
			{ID: 2, Kind: "step", Name: "compile", Parent: 1},
		}}, Attempts: []engine.Attempt{{Invocation: 2, Number: 1}}},
		engine.Event{Kind: engine.Authorized, At: start, Authorizations: []engine.Authorization{
			{Invocation: 2, Number: 1, Agent: "private-host"},
		}},
	)
	progress := &engine.Progress{Completed: 1, Total: 5, At: start + 3e6, Unit: "files"}
	if _, err := db.Heartbeat(t.Context(), "live", []runs.Progress{
		{ID: 1, Status: "pending", Sample: progress},
		{ID: 2, Status: "running", Attempt: 1, Timing: engine.Timing{StartedAt: start}, Sample: progress},
	}); err != nil {
		t.Fatal(err)
	}
	reads := 0
	api := &dashboard.Insights{Forecast: forecast.Observer{
		Profiles: forecast.New(db),
		Identity: func(ctx context.Context, id string) (insights.Identity, error) {
			reads++
			return insights.Identity{}, context.DeadlineExceeded // measurements still work
		},
		Hints: func(context.Context, string, runs.Execution) forecast.Hints {
			return forecast.Hints{Deadline: start + 6e6}
		},
	}}
	h := dashboard.CoordinatorHandler(runs.Service{Store: db}, "private.db", func() uint64 { return 1 }, true, api)
	allow := false
	a := &dashboard.Access{Check: func(context.Context, string) (dashboard.RunAccess, error) {
		if !allow {
			return dashboard.RunAccess{}, runs.ErrNotFound
		}
		return dashboard.RunAccess{}, nil
	}}
	request(t, h, a, "run?id=live", 404)
	allow = true
	request(t, h, a, "run?id=live&view=names", 200)
	if reads != 0 {
		t.Fatal("looked up history before authorization or in names-only view")
	}
	for _, offset := range []string{"0", "1"} {
		body := request(t, h, a, "run?id=live&limit=1&offset="+offset, 200)
		var response struct {
			Forecast forecast.Prediction
			Progress engine.Progress
		}
		if err := json.Unmarshal([]byte(body), &response); err != nil {
			t.Fatal(err)
		}
		f := response.Forecast
		if response.Progress != *progress || f.RemainingUs <= 0 || !f.AtRisk || f.At <= start || strings.Contains(body, "private-host") {
			t.Fatalf("invalid run estimate: %s", body)
		}
		if _, ok := f.Steps[2]; ok != (offset == "1") {
			t.Fatalf("off-window estimates: %s", body)
		}
	}
}
