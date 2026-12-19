package trigger_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/catalog"
	"nebula/internal/engine"
	"nebula/internal/orchestration"
	"nebula/internal/trigger"
)

func TestAutomationHistory(t *testing.T) {
	testAutomationHistory(t, filepath.Join(t.TempDir(), "history.db"))
}

func testAutomationHistory(t *testing.T, path string) {
	ctx := t.Context()
	db, ledger, _ := fixtureAt(t, path)
	c := ledger.Catalog
	s := c.Triggers
	revision := publishFeed(t, c, "old", `private:feed.on("ready",job),stored:feed.on("ready",job,{keepPayload:true})`)
	sources, err := s.Sources(ctx)
	if err != nil || len(sources) != 1 {
		t.Fatal(sources, err)
	}
	src := sources[0]
	const payload = `{"type":"ready","data":{"privateBody":1234567890123456789}}`
	send := func(key, data string) string {
		t.Helper()
		r, err := s.Ingest(ctx, src, key, []byte(data), signalLimits)
		if err != nil {
			t.Fatal(err)
		}
		return r.ReceiptID
	}
	ignored := send("ignored-event", `{"type":"unused","data":"ignoredBody"}`)
	receipt := send("Unique%_Id", payload)
	send("Unique%_Id", payload)
	event, err := s.EventTrace(ctx, receipt)
	if err != nil || event.Event == nil || string(event.Event.Payload) != payload ||
		event.Event.Duplicates != 1 || len(event.Deliveries) != 2 {
		t.Fatal(event, err)
	}
	private, stored := event.Deliveries[0], event.Deliveries[1]
	if private.Name != "private" || stored.Name != "stored" || private.Payload != nil || stored.Payload != nil {
		t.Fatal("expected ordered metadata, with one shared event payload", event)
	}
	detail := func(id string) trigger.Entry {
		t.Helper()
		trace, err := s.DeliveryTrace(ctx, id)
		if err != nil || len(trace.Deliveries) != 1 || trace.Deliveries[0].ID != id ||
			trace.Event == nil || trace.Event.ReceiptID != receipt || trace.Event.Payload != nil {
			t.Fatal(trace, err)
		}
		return trace.Deliveries[0]
	}
	if d := detail(private.ID); d.Payload != nil || d.Replayable || d.Input != nil {
		t.Fatal("exposed pending work", d)
	}
	w, err := s.Pending(ctx)
	if err != nil || w.ID != private.ID {
		t.Fatal(w, err)
	}
	if err := s.Reject(ctx, w, "invalid", "validation error"); err != nil {
		t.Fatal(err)
	}
	w, err = s.Pending(ctx)
	if err != nil || w.ID != stored.ID {
		t.Fatal(w, err)
	}
	const input = `{"mappedPrivate":9007199254740993}`
	plan, err := c.Prepare(ctx, "integration", "job", catalog.Parameters{Input: json.RawMessage(input)}, true, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	plan.Delivery = &w
	if err := ledger.Submit(ctx, "execution", "profile", []byte("body"), "normal", plan); err != nil {
		t.Fatal(err)
	}
	if err := db.Append(ctx, "execution", 0, engine.Event{Kind: engine.Started, At: time.Now().UnixMicro()}); err != nil {
		t.Fatal(err)
	}
	if err := db.Append(ctx, "execution", 1, engine.Event{Kind: engine.Canceled, At: time.Now().UnixMicro()}); err != nil {
		t.Fatal(err)
	}
	if d := detail(private.ID); d.Payload != nil || d.Replayable {
		t.Fatal("sibling retention grant leaked", d)
	}
	if d := detail(stored.ID); string(d.Payload) != payload || string(d.Input) != input || !d.Replayable ||
		d.RunStatus != "canceled" || d.Status != "submitted" {
		t.Fatal("expected retained event and exact admitted input", d)
	}
	summary, err := s.Summary(ctx, time.Now())
	if err != nil || summary.Sources[src.ID].Count != 2 || summary.Sources[src.ID].Latest.ReceiptID != receipt ||
		summary.Triggers[stored.TriggerID].Count != 1 || summary.Triggers[stored.TriggerID].Latest.RunStatus != "canceled" {
		t.Fatal(summary, err)
	}
	checkMetadata(t, summary)
	summary, err = s.Summary(ctx, time.UnixMicro(stored.ReceivedAt).Add(24*time.Hour))
	if err != nil || summary.Triggers[stored.TriggerID].Count != 0 || summary.Sources[src.ID].Count != 0 ||
		summary.Triggers[stored.TriggerID].Latest.ID != stored.ID {
		t.Fatal("exclusive lower bound must not hide latest", summary, err)
	}
	page := func(q trigger.ActivityQuery, want int) trigger.HistoryPage {
		t.Helper()
		q.Until = time.Now().UnixMicro()
		p, err := s.Activity(ctx, q)
		if err != nil || p.Total != want || len(p.Rows) != want {
			t.Fatalf("%+v: %+v %v", q, p, err)
		}
		checkMetadata(t, p)
		return p
	}
	p := page(trigger.ActivityQuery{Source: src.ID, Status: "invalid"}, 1)
	if p.Counts["submitted"] != 1 || p.Counts["ignored"] != 1 || p.Rows[0].Event.ReceiptID != receipt ||
		p.Rows[0].Delivery.ID != private.ID {
		t.Fatal(p)
	}
	page(trigger.ActivityQuery{Project: "integration", Pipeline: "job", Deliveries: true}, 2)
	page(trigger.ActivityQuery{Source: src.ID, Search: "feed " + revision[:8]}, 2)
	page(trigger.ActivityQuery{Trigger: stored.TriggerID, Source: src.ID}, 1)
	page(trigger.ActivityQuery{Search: "UNIQUE%_id DUPLICATE " + revision[:8]}, 2)
	page(trigger.ActivityQuery{Search: "uniqueXXid"}, 0)
	page(trigger.ActivityQuery{Search: "privateBody"}, 0)
	page(trigger.ActivityQuery{Search: "mappedPrivate"}, 0)
	page(trigger.ActivityQuery{Search: "validation " + receipt}, 1)
	page(trigger.ActivityQuery{Search: "execution CANCELED " + stored.ID}, 1)
	page(trigger.ActivityQuery{Since: stored.ReceivedAt}, 0)
	// Removal does not discard the pinned route, or mutate its input.
	replay, err := s.Replay(ctx, stored.TriggerID, stored.ID)
	if err != nil {
		t.Fatal(err)
	}
	trace, err := s.DeliveryTrace(ctx, replay)
	if err != nil || trace.Event != nil || len(trace.Deliveries) != 1 || trace.Deliveries[0].Original != stored.ID {
		t.Fatal(trace, err)
	}
	page(trigger.ActivityQuery{Search: "replay " + stored.ID}, 1)
	publishFeed(t, c, "new", `stored:feed.on("other",job)`)
	trace, err = s.EventTrace(ctx, receipt)
	if err != nil || len(trace.Deliveries) != 2 || trace.Deliveries[1].Input != nil ||
		trace.Deliveries[0].Name != "private" || trace.Deliveries[1].Revision != revision {
		t.Fatal(trace, err)
	}
	if d := detail(stored.ID); string(d.Input) != input || d.Name != "stored" || d.Revision != revision {
		t.Fatal("republish changed the delivery", d)
	}
	if err := s.Expire(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EventTrace(ctx, ignored); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("expired receipt", err)
	}
	if _, err := s.DeliveryTrace(ctx, stored.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("expired delivery", err)
	}
	page(trigger.ActivityQuery{Search: "replay " + stored.ID}, 1)
	trace, err = s.DeliveryTrace(ctx, replay)
	if err != nil || len(trace.Deliveries) != 1 || string(trace.Deliveries[0].Payload) != payload ||
		trace.Deliveries[0].Original != stored.ID {
		t.Fatal("replay lost its retained payload or original", trace, err)
	}
}

func checkMetadata(t *testing.T, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{`"input":`, `"payload":`, "privateBody", "mappedPrivate", "ignoredBody", "SOURCE_KEY"} {
		if strings.Contains(string(b), secret) {
			t.Fatalf("private metadata %q in %s", secret, b)
		}
	}
}

func TestAutomationSignal(t *testing.T) {
	testAutomationSignal(t, filepath.Join(t.TempDir(), "history.db"))
}

func testAutomationSignal(t *testing.T, path string) {
	ctx := t.Context()
	db, ledger, _ := fixtureAt(t, path)
	s := ledger.Catalog.Triggers
	src := publishSignals(t, ledger.Catalog, "signal.old")["feed"]
	startSignalRun(t, db, ledger, "existing", "demo", "a")
	r, err := s.Ingest(ctx, src, "producer", []byte(`{"type":"done","data":{"runId":"existing","key":"k","data":"privateBody"}}`), signalLimits)
	if err != nil {
		t.Fatal(err)
	}
	publishSignals(t, ledger.Catalog, "signal.new")
	q := trigger.ActivityQuery{Project: "demo", Until: time.Now().UnixMicro()}
	p, err := s.Activity(ctx, q)
	if err != nil || p.Total != 2 || p.Counts["signal"] != 1 || p.Counts["pending"] != 1 {
		t.Fatal(p, err)
	}
	checkMetadata(t, p)
	q.Status, q.Search = "signal", "demo/a existing signal.old"
	p, err = s.Activity(ctx, q)
	if err != nil || p.Total != 1 || p.Rows[0].Status != "signal" || p.Rows[0].Delivery != nil ||
		p.Rows[0].Event.SignalRun != "existing" || p.Rows[0].Event.Signal.Name != "results" {
		t.Fatal(p, err)
	}
	trace, err := s.EventTrace(ctx, r.ReceiptID)
	if err != nil || len(trace.Deliveries) != 1 || trace.Event.Payload != nil || trace.Event.Signal.Signal != "signal.old" {
		t.Fatal(trace, err)
	}
	q.Status, q.Deliveries = "", true
	if p, err := s.Activity(ctx, q); err != nil || p.Total != 0 {
		t.Fatal(p, err)
	}
}

func TestAutomationRemovedSource(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "history.db")
	_, ledger, _ := fixtureAt(t, path)
	s := ledger.Catalog.Triggers
	publishFeed(t, ledger.Catalog, "v1", "")
	sources, err := s.Sources(ctx)
	if err != nil || len(sources) != 1 {
		t.Fatal(sources, err)
	}
	r, err := s.Ingest(ctx, sources[0], "no-match", []byte(`{"type":"unused","data":null}`), signalLimits)
	if err != nil {
		t.Fatal(err)
	}
	// Neither a subscription nor a run can recover this event's project.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := trigger.Reconcile(ctx, tx, "integration", nil, nil, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	p, err := s.Activity(ctx, trigger.ActivityQuery{
		Until: time.Now().UnixMicro(), Project: "integration", Status: "ignored", Search: "feed no-match",
	})
	if err != nil || p.Total != 1 || len(p.Rows) != 1 || p.Rows[0].Delivery != nil ||
		p.Rows[0].Event.ReceiptID != r.ReceiptID || p.Rows[0].Event.Project != "integration" {
		t.Fatal(p, err)
	}
	trace, err := s.EventTrace(ctx, r.ReceiptID)
	if err != nil || trace.Deliveries == nil || len(trace.Deliveries) != 0 || trace.Event.Name != "feed" {
		t.Fatal(trace, err)
	}
}

func TestActivityPages(t *testing.T) {
	ctx := t.Context()
	_, ledger, _ := fixture(t)
	s := ledger.Catalog.Triggers
	timer, err := s.Edit(ctx, trigger.Trigger{Project: "demo", TriggerSpec: orchestration.TriggerSpec{
		Name: "old", Kind: "interval", Every: "1h", Pipeline: "a", Missed: "all", Limit: 41,
	}}, "save")
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMicro(timer.NextAt).Add(40 * time.Hour)
	if _, err := s.Advance(ctx, now); err != nil {
		t.Fatal(err)
	}
	timer.Name, timer.Pipeline, timer.Owner, timer.NextAt = "new", "b", "", 0
	if _, err := s.Edit(ctx, timer, "save"); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for page, n := range []int{20, 20, 1} {
		q := trigger.ActivityQuery{Page: page + 1, Project: "demo", Pipeline: "a", Until: now.UnixMicro(), Search: "schedule old"}
		p, err := s.Activity(ctx, q)
		if err != nil || len(p.Rows) != n || p.Total != 41 {
			t.Fatal(p, err)
		}
		for _, row := range p.Rows {
			d := row.Delivery
			if row.Event != nil || d.Name != "old" || d.Pipeline != "a" || d.Kind != "interval" || seen[d.ID] {
				t.Fatal(row, d)
			}
			seen[d.ID] = true
		}
	}
}

func BenchmarkAutomation(b *testing.B) {
	path := filepath.Join(b.TempDir(), "automation.db")
	_, ledger, _ := fixtureAt(b, path)
	ctx := b.Context()
	s := ledger.Catalog.Triggers
	tr, err := s.Edit(ctx, trigger.Trigger{Project: "demo", TriggerSpec: orchestration.TriggerSpec{
		Name: "test", Kind: "webhook", Pipeline: "a", Authentication: "bearer", SecretEnv: "HOOK",
	}}, "save")
	if err != nil {
		b.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	_, err = db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<100000)
		INSERT INTO trigger_deliveries(id,trigger_id,version,project,config,revision,received,dedupe,status)
		SELECT 'evt_'||i,t.id,1,t.project,t.config,'rev',?-i*1000,'hook:'||i,'filtered' FROM n,triggers t WHERE t.id=?`, now.UnixMicro(), tr.ID)
	if err != nil {
		b.Fatal(err)
	}
	for _, task := range []string{"summary", "activity", "search"} {
		b.Run(task+"/100k", func(b *testing.B) {
			q := trigger.ActivityQuery{Since: now.Add(-24 * time.Hour).UnixMicro(), Until: now.UnixMicro()}
			if task == "search" {
				q.Search = "evt_99999"
			}
			for b.Loop() {
				if task == "summary" {
					if _, err := s.Summary(ctx, now); err != nil {
						b.Fatal(err)
					}
				} else if _, err := s.Activity(ctx, q); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
