package trigger_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nebula/internal/catalog"
	"nebula/internal/cluster"
	"nebula/internal/orchestration"
	"nebula/internal/project"
	"nebula/internal/trigger"
)

func publishFeed(t testing.TB, c *catalog.Store, version, rules string) string {
	t.Helper()
	dir := t.TempDir()
	config := `import {project,source} from "@nebula/sdk/project"
	import job from "./job.ts"
	const feed=source({secretEnv:"SOURCE_KEY"})
	export default project({name:"integration",pipelines:{job},sources:{feed},triggers:{` + rules + `}})`
	job := `import {pipeline} from "@nebula/sdk";export default pipeline("` + version + `",p=>p)`
	for name, content := range map[string]string{"nebula.ts": config, "job.ts": job} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	revs, err := c.Publish(t.Context(), p, "published")
	if err != nil {
		t.Fatal(err)
	}
	return revs["job"]
}

func TestWebhookReceiptFences(t *testing.T) {
	testWebhookReceiptFences(t, filepath.Join(t.TempDir(), "history.db"))
}

func testWebhookReceiptFences(t *testing.T, path string) {
	ctx := t.Context()
	_, ledger, _ := fixtureAt(t, path)
	store := ledger.Catalog.Triggers
	src := publishSignals(t, ledger.Catalog, "done")["hooks"]
	raw := json.RawMessage(`{"event":"ping","headers":{},"body":null}`)
	accept := func() {
		t.Helper()
		if got, err := store.Ingest(ctx, src, "id", raw, signalLimits); err != nil || got.Status != "accepted" {
			t.Fatal(got, err)
		}
	}
	accept()
	src = publishSignals(t, ledger.Catalog, "changed")["hooks"]
	// Interleave retention and ID reuse between selection and the write.
	// Even an identical digest belongs to a different receipt now.
	replace := func(pinned orchestration.SourceSpec) (json.RawMessage, error) {
		if pinned.Signals["done"].Signal != "done" {
			t.Fatal("lost original config", pinned)
		}
		if err := store.Expire(ctx, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		accept()
		return raw, nil
	}
	if _, err := store.IngestWebhook(ctx, src, "id", replace, signalLimits); err != trigger.ErrConflict {
		t.Fatal("stale receipt", err)
	}
	pause := func(orchestration.SourceSpec) (json.RawMessage, error) {
		return raw, store.PauseSource(ctx, src.ID, src.Version, true)
	}
	if _, err := store.IngestWebhook(ctx, src, "id", pause, signalLimits); err != trigger.ErrConflict {
		t.Fatal("stale authorization", err)
	}
	if rows, err := store.SourceHistory(ctx, src.ID); err != nil || len(rows) != 1 || rows[0].Duplicates != 0 {
		t.Fatal(rows, err)
	}
}

func TestSharedReceipt(t *testing.T) {
	testSharedReceipt(t, filepath.Join(t.TempDir(), "history.db"))
}

func testSharedReceipt(t *testing.T, path string) {
	db, ledger, _ := fixtureAt(t, path)
	ctx := t.Context()
	c := ledger.Catalog
	store := c.Triggers
	const rules = `Z:feed.on("ready",job,{keepPayload:true,input:data=>({msg:"old-"+data.msg})}),
	b:feed.on("ready",job),other:feed.on("other",job)`
	old := publishFeed(t, c, "old", rules)
	sources, err := store.Sources(ctx)
	if err != nil || len(sources) != 1 || len(sources[0].Subscriptions) != 3 {
		t.Fatal(sources, err)
	}
	src := sources[0]
	limits := trigger.Limits{Events: 1, Bytes: 4096}
	data := []byte(`{"type":"ready","data":{"msg":"abc"}}`)
	const n = 32
	receipts := make([]trigger.Receipt, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			r, err := store.Ingest(ctx, src, "page/1", data, limits)
			if err != nil {
				t.Error(err)
			}
			receipts[i] = r
		})
	}
	wg.Wait()
	created := 0
	for _, r := range receipts {
		if r.ReceiptID == "" || r.ReceiptID != receipts[0].ReceiptID {
			t.Fatal(receipts)
		}
		if r.Status == "accepted" {
			created++
		}
	}
	items, err := store.SourceHistory(ctx, src.ID)
	if err != nil || len(items) != 1 || len(items[0].Deliveries) != 2 || items[0].Duplicates != n-1 || created != 1 {
		t.Fatal(items, err)
	}
	if _, err := store.Ingest(ctx, src, "page/1", []byte(`{"type":"ready","data":false}`), limits); !errors.Is(err, trigger.ErrEventID) {
		t.Fatal("event ID reused with different content:", err)
	}
	if _, err := store.Ingest(ctx, src, "page/2", data, limits); !errors.Is(err, trigger.ErrSaturated) {
		t.Fatal("expected producer backpressure", err)
	}
	if err := store.PauseSource(ctx, src.ID, src.Version, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Ingest(ctx, src, "page/2", data, limits); !errors.Is(err, trigger.ErrConflict) {
		t.Fatal("stale authorization", err)
	}
	next := publishFeed(t, c, "new", `Z:feed.on("ready",job,{input:data=>({msg:"new"})}),b:feed.on("ready",job)`)
	// Lose all coordinator state after acceptance, with old callbacks still
	// pending and a newer definition already published.
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	ledger, err = cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	c, store = ledger.Catalog, ledger.Catalog.Triggers
	current, err := store.GetSource(ctx, src.ID)
	if err != nil || next == old || !current.Paused || current.Pending != 1 || current.PendingBytes != int64(len(data)) {
		t.Fatal(current, err)
	}
	if r, err := store.Ingest(ctx, current, "page/1", data, limits); err != nil || r.ReceiptID != receipts[0].ReceiptID {
		t.Fatal("lost original receipt", r, err)
	}
	for i, want := range []string{`{"msg":"old-abc"}`, `{"msg":"abc"}`} {
		w, err := store.Pending(ctx)
		if err != nil || w.Revision != old {
			t.Fatal(w, err)
		}
		input, matched, err := store.Evaluate(ctx, w.Trigger, w.Event)
		if err != nil || !matched || string(input) != want {
			t.Fatalf("lost subscription pin: %s %v", input, err)
		}
		if i == 0 {
			plan, err := c.Prepare(ctx, "integration", "job", catalog.Parameters{Revision: old, Input: input}, true, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			plan.Delivery = &w
			if err := ledger.Submit(ctx, "one", "profile", []byte("body"), "normal", plan); err != nil {
				t.Fatal(err)
			}
			if err := ledger.Submit(ctx, "two", "profile", []byte("body"), "normal", plan); !errors.Is(err, trigger.ErrConflict) {
				t.Fatal("double admission", err)
			}
		} else if err := store.Reject(ctx, w, "invalid", "error\x00:"+strings.Repeat("é", 512)); err != nil {
			t.Fatal(err)
		}
		state, err := store.GetSource(ctx, src.ID)
		if err != nil || state.Pending != 1-i || state.PendingBytes != int64((1-i)*len(data)) {
			t.Fatal("incorrect capacity after settling delivery", state, err)
		}
	}
	items, err = store.SourceHistory(ctx, src.ID)
	if err != nil || items[0].Status != "processed" || items[0].Deliveries[0].Run != "one" || items[0].Deliveries[1].Status != "invalid" {
		t.Fatal(items, err)
	}
	for i, d := range items[0].Deliveries {
		_, err := store.Replay(ctx, d.TriggerID, d.ID)
		if (err == nil) != (i == 0) || d.Replayable != (i == 0) {
			t.Fatal("replay ignored per-subscription retention", d, err)
		}
	}
	if err := store.Expire(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if items, err := store.SourceHistory(ctx, src.ID); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
	w, err := store.Pending(ctx)
	if err != nil || w.Trigger.Name != "Z" || w.Revision != old || string(w.Event) != string(data) {
		t.Fatal("replay disappeared with original receipt", w, err)
	}
	if err := store.Reject(ctx, w, "filtered", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pending(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestSourceBoundsAndRemoval(t *testing.T) {
	testSourceBoundsAndRemoval(t, filepath.Join(t.TempDir(), "history.db"))
}

func testSourceBoundsAndRemoval(t *testing.T, path string) {
	_, ledger, _ := fixtureAt(t, path)
	c := ledger.Catalog
	ctx := t.Context()
	store := c.Triggers
	publishFeed(t, c, "v1", `a:feed.on("ready",job)`)
	sources, err := store.Sources(ctx)
	if err != nil || len(sources) != 1 {
		t.Fatal(sources, err)
	}
	src := sources[0]
	body := []byte(`{"type":"ready","data":null}`)
	limits := trigger.Limits{Events: 2, Bytes: int64(len(body))}
	if _, err := store.Ingest(ctx, src, "one", []byte(`{"type":"ready","data":"longer"}`), limits); !errors.Is(err, trigger.ErrEventSize) {
		t.Fatal("event too large even for an empty source:", err)
	}
	if _, err := store.Ingest(ctx, src, "one", body, limits); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Ingest(ctx, src, "two", body, limits); !errors.Is(err, trigger.ErrSaturated) {
		t.Fatal(err)
	}
	if err := store.Expire(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	publishFeed(t, c, "v2", "")
	if state, err := store.GetSource(ctx, src.ID); err != nil || state.Pending != 0 || state.PendingBytes != 0 {
		t.Fatal(state, err)
	}
	if items, err := store.SourceHistory(ctx, src.ID); err != nil || len(items) != 1 || items[0].Deliveries[0].Status != "invalid" {
		t.Fatal(items, err)
	}
}

func BenchmarkSourceFanout(b *testing.B) {
	_, ledger, _ := fixture(b)
	c := ledger.Catalog
	publishFeed(b, c, "bench", `a:feed.on("ready",job),b:feed.on("ready",job)`)
	sources, err := c.Triggers.Sources(b.Context())
	if err != nil {
		b.Fatal(err)
	}
	limits := trigger.Limits{Events: 1 << 30, Bytes: 1 << 40}
	body := []byte(`{"type":"ready","data":{"msg":"example"}}`)
	i := 0
	for b.Loop() {
		i++
		if _, err := c.Triggers.Ingest(b.Context(), sources[0], fmt.Sprint(i), body, limits); err != nil {
			b.Fatal(err)
		}
	}
}
