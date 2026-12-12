package trigger_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"nebula/internal/catalog"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/project"
	"nebula/internal/trigger"
)

var signalLimits = trigger.Limits{Events: 10, Bytes: 1 << 20}

func publishSignals(t *testing.T, c *catalog.Store, name string) map[string]trigger.Source {
	t.Helper()
	dir := t.TempDir()
	config := `import {project,source,defineWebhookProvider} from "@nebula/sdk/project"
	import {signal} from "@nebula/sdk/events"
	import a from "./a.ts"
	const completed = signal("` + name + `", () => { throw Error("not called at intake") })
	const feed = source({secretEnv:"KEY"})
	const other = source({secretEnv:"OTHER"})
	const decoded = source({secretEnv:"DECODE",events:{
		done(raw) {
			if (raw.code !== 0) throw Error("bad code")
			return {runId:raw.target,key:"decoded",data:raw.code}
		}
	}})
	const hooks = defineWebhookProvider({
		name:"hooks",authentication:"hmac",deliveryId:"X-ID",eventType:"X-Type",
		normalize:({event,body})=>event==="ping"?null:{type:"done",data:{runId:body.target,key:event,data:null}}
	})({secretEnv:"WEBHOOK"})
	export default project({name:"demo",pipelines:{a},sources:{feed,other,decoded,hooks},
		signals:{results:feed.route("done",a,completed),mapped:decoded.route("done",a,completed),
			web:hooks.route("done",a,completed)},
		triggers:{audit:feed.on("done",a)}
	})`
	for file, code := range map[string]string{
		"nebula.ts": config,
		"a.ts":      `import {pipeline} from "@nebula/sdk";export default pipeline("release",p=>p)`,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(code), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Publish(t.Context(), p, "published"); err != nil {
		t.Fatal(err)
	}
	items, err := c.Triggers.Sources(t.Context())
	if err != nil || len(items) != 4 {
		t.Fatal(items, err)
	}
	sources := map[string]trigger.Source{}
	for _, s := range items {
		sources[s.Name] = s
	}
	return sources
}

func startSignalRun(t *testing.T, db *history.SQLite, ledger *cluster.Ledger, run, project, pipeline string) {
	t.Helper()
	ctx := t.Context()
	if project != "" {
		plan, err := ledger.Catalog.Prepare(ctx, project, pipeline, catalog.Parameters{}, true, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err := ledger.Submit(ctx, run, "profile", []byte("body"), "normal", plan); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Append(ctx, run, 0, engine.Event{Kind: engine.Started, At: time.Now().UnixMicro()}); err != nil {
		t.Fatal(err)
	}
}

func TestSignalAndFanoutCommitOnce(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "history.db")
	db, ledger, _ := fixtureAt(t, path)
	store := ledger.Catalog.Triggers
	src := publishSignals(t, ledger.Catalog, "tests.finished")["feed"]
	startSignalRun(t, db, ledger, "run", "demo", "a")
	const data = `{"count":9007199254740993}`
	body := []byte(`{"type":"done","data":{"runId":"run","key":"v1","data":` + data + `}}`)

	// Fail the last write after both the inbox and fan-out have been staged.
	// A retry must still find an empty slot and no previous delivery.
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(`CREATE TRIGGER reject_receipt BEFORE INSERT ON source_events
		BEGIN SELECT raise(ABORT,'no receipt'); END`); err != nil {
		t.Fatal(err)
	}
	send := func() (trigger.Receipt, error) { return store.Ingest(ctx, src, "first", body, signalLimits) }
	if r, err := send(); err == nil || !strings.Contains(err.Error(), "no receipt") || r.Signaled {
		t.Fatal(r, err)
	}
	if _, err := conn.Exec(`DROP TRIGGER reject_receipt`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pending(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("leaked fan-out", err)
	}
	var wg sync.WaitGroup
	receipts := make([]trigger.Receipt, 8)
	for i := range receipts {
		wg.Go(func() {
			r, err := send()
			if err != nil {
				t.Error(err)
			}
			receipts[i] = r
		})
	}
	wg.Wait()
	id := receipts[0].ReceiptID
	signaled := 0
	for _, r := range receipts {
		if r.ReceiptID != id || r.Signaled != (r.Status == "accepted") {
			t.Fatal(receipts)
		}
		if r.Signaled {
			signaled++
			wire, _ := json.Marshal(r)
			if strings.Contains(strings.ToLower(string(wire)), "signal") {
				t.Fatal("leaked destination", string(wire))
			}
		}
	}
	items, err := store.SourceHistory(ctx, src.ID)
	if err != nil || signaled != 1 || len(items) != 1 || len(items[0].Deliveries) != 1 || items[0].Duplicates != len(receipts)-1 {
		t.Fatal(receipts, items, err)
	}
	w, err := store.Pending(ctx)
	if err != nil || w.Receipt != id || string(w.Event) != string(body) {
		t.Fatal(w, err)
	}
	if err := store.Reject(ctx, w, "filtered", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Ingest(ctx, src, "again", body, signalLimits); err != trigger.ErrEvent {
		t.Fatal("closed signal slot should suppress the entire fan-out", err)
	}

	// Changing just the static route fences previously authenticated requests.
	// The committed receipt is authoritative even if the new route differs.
	current := publishSignals(t, ledger.Catalog, "tests.changed")["feed"]
	if src.ID != current.ID || src.Version == current.Version || current.Pending != 0 || current.PendingBytes != 0 {
		t.Fatal(current)
	}
	if _, err := send(); err != trigger.ErrConflict {
		t.Fatal("stale authorization", err)
	}
	if r, err := store.Ingest(ctx, current, "first", body, signalLimits); err != nil || r.ReceiptID != id || r.Status != "duplicate" || r.Signaled {
		t.Fatal(r, err)
	}
	if _, err := store.Ingest(ctx, current, "first", []byte(`{"type":"done","data":null}`), signalLimits); err != trigger.ErrEventID {
		t.Fatal("reused ID should precede validation", err)
	}
	items, err = store.SourceHistory(ctx, current.ID)
	if err != nil || len(items) != 1 || items[0].Signal == nil || items[0].Signal.Signal != "tests.finished" {
		t.Fatal("missing original signal route", items, err)
	}
	if err := store.Expire(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Source retention and publication do not own an early signal. Register
	// both names now; only the original route should be ready.
	at := time.Now().UnixMicro()
	if err := db.Append(ctx, "run", 1, engine.Event{Kind: engine.Dispatched, At: at, Signals: []engine.SignalWait{
		{Invocation: 1, Name: "tests.changed", Key: "v1", Deadline: at + 1000000},
		{Invocation: 2, Name: "tests.finished", Key: "v1", Deadline: at + 1000000},
	}}); err != nil {
		t.Fatal(err)
	}
	got, err := db.NextSignal(ctx, "run", at)
	if err != nil || got.Invocation != 2 || got.ReceivedAt != items[0].ReceivedAt || string(got.Data) != data {
		t.Fatalf("early signal: %+v %v", got, err)
	}
}

func TestSignalScopeAndValidation(t *testing.T) {
	ctx := t.Context()
	db, ledger, p := fixture(t)
	p.Name = "elsewhere"
	if _, err := ledger.Catalog.Publish(ctx, p, "published"); err != nil {
		t.Fatal(err)
	}
	store := ledger.Catalog.Triggers
	sources := publishSignals(t, ledger.Catalog, "fixed")
	feed := sources["feed"]
	startSignalRun(t, db, ledger, "other-project", "elsewhere", "a")
	startSignalRun(t, db, ledger, "other-pipeline", "demo", "b")
	startSignalRun(t, db, ledger, "direct", "", "")
	startSignalRun(t, db, ledger, "closed", "demo", "a")
	if err := db.Append(ctx, "closed", 1, engine.Event{Kind: engine.Finished, At: time.Now().UnixMicro()}); err != nil {
		t.Fatal(err)
	}
	startSignalRun(t, db, ledger, "target", "demo", "a")
	send := func(data string) (trigger.Receipt, error) {
		return store.Ingest(ctx, feed, "one", []byte(`{"type":"done","data":`+data+`}`), signalLimits)
	}
	const template = `{"runId":%q,"key":"v1","data":null}`
	for _, run := range []string{"missing", "direct", "other-pipeline", "other-project", "closed", "  "} {
		if r, err := send(fmt.Sprintf(template, run)); err != trigger.ErrEvent || r.ReceiptID != "" {
			t.Fatalf("unexpected result for %q: %+v %v", run, r, err)
		}
	}
	for _, data := range []string{
		`null`, `[]`, `{"runId":"target","key":"v1"}`, `{"runId":"target","key":1,"data":null}`,
		`{"runId":"target","key":" ","data":null}`, `{"runId":"target","key":"v\u0000","data":null}`,
		`{"runId":"target","key":"` + strings.Repeat("é", 129) + `","data":null}`,
		`{"runId":"target","Key":"k","data":null}`, `{"runId":"target","run\u0049d":"target","key":"k","data":0}`,
		`{"runId":"target","key":"k","data":0,"signal":"other"}`, `{"runId":"target","key":"k","data":0,"pipeline":"b"}`,
	} {
		if _, err := send(data); err != trigger.ErrEvent {
			t.Fatalf("accepted %q: %v", data, err)
		}
	}
	if _, err := send(`{"runId":"target","key":"v1","data":"` + strings.Repeat("x", 65535) + `"}`); err != trigger.ErrEvent {
		t.Fatal("signal limit", err)
	}
	if items, err := store.SourceHistory(ctx, feed.ID); err != nil || len(items) != 0 {
		t.Fatal("rejected event left receipts", items, err)
	}
	if _, err := store.Pending(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("rejected event left a delivery", err)
	}
	valid := fmt.Sprintf(template, "target")
	raw := []byte(`{"type":"done","data":` + valid + `}`)
	if r, err := store.Ingest(ctx, sources["other"], "one", raw, signalLimits); err != nil || r.Signaled {
		t.Fatal("unconfigured source", r, err)
	}
	if r, err := send(valid); err != nil || !r.Signaled {
		t.Fatal("rejected events must not reserve IDs", r, err)
	}
}

func TestSignalsUseNormalizedEvents(t *testing.T) {
	testSignals(t, filepath.Join(t.TempDir(), "history.db"))
}

func testSignals(t *testing.T, path string) {
	ctx := t.Context()
	db, ledger, _ := fixtureAt(t, path)
	store := ledger.Catalog.Triggers
	sources := publishSignals(t, ledger.Catalog, "fixed")
	startSignalRun(t, db, ledger, "run", "demo", "a")
	if _, err := store.Ingest(ctx, sources["decoded"], "one", []byte(`{"type":"done","data":{"code":1}}`), signalLimits); !errors.Is(err, trigger.ErrEvent) {
		t.Fatal(err)
	}
	if r, err := store.Ingest(ctx, sources["hooks"], "ignored", []byte(`{"event":"ping","body":null}`), signalLimits); err != nil || r.Signaled {
		t.Fatal(r, err)
	}
	for _, tc := range []struct{ source, raw, key, data string }{
		{"decoded", `{"type":"done","data":{"target":"run","code":0}}`, "decoded", "0"},
		{"hooks", `{"event":"v2","body":{"target":"run"}}`, "v2", "null"},
	} {
		src := sources[tc.source]
		r, err := store.Ingest(ctx, src, "one", []byte(tc.raw), signalLimits)
		if err != nil || !r.Signaled {
			t.Fatal(r, err)
		}
		items, err := store.SourceHistory(ctx, src.ID)
		i := slices.IndexFunc(items, func(e trigger.SourceEvent) bool { return e.ReceiptID == r.ReceiptID })
		if err != nil || i < 0 || items[i].Signal == nil || items[i].Signal.Signal != "fixed" {
			t.Fatal("missing signal route", items, err)
		}
		// The receipt ID, not the shared upstream ID, identifies a delivery.
		duplicate, err := db.SendSignal(ctx, history.Signal{
			Run: "run", Name: "fixed", Key: tc.key, ID: r.ReceiptID, Data: json.RawMessage(tc.data),
		})
		if err != nil || !duplicate {
			t.Fatal("wrong inbox delivery", err)
		}
		state, err := store.GetSource(ctx, src.ID)
		if err != nil || state.Pending != 0 || state.PendingBytes != 0 {
			t.Fatal("signal-only event charged as pending", state, err)
		}
	}
}
