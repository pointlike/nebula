package trigger_test

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nebula/internal/catalog"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/project"
	"nebula/internal/trigger"
)

func fixture(t testing.TB) (*history.Store, *cluster.Ledger, project.Project) {
	return fixtureAt(t, filepath.Join(t.TempDir(), "history.db"))
}

func fixtureAt(t testing.TB, path string) (*history.Store, *cluster.Ledger, project.Project) {
	t.Helper()
	ctx := t.Context()
	db, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ledger.Close() })
	s := orchestration.Snapshot{Entry: "job.ts", Sources: map[string]string{"job.ts": `import { pipeline } from "@nebula/sdk";export default pipeline("job",async p=>p)`}}
	p := project.Project{Name: "demo", Pipelines: map[string]orchestration.Snapshot{"a": s, "b": s}}
	if _, err = ledger.Catalog.Publish(ctx, p, "published"); err != nil {
		t.Fatal(err)
	}
	return db, ledger, p
}

func TestAtomicScheduleAndDeliveryFences(t *testing.T) {
	testSchedule(t, filepath.Join(t.TempDir(), "history.db"))
}

func testSchedule(t *testing.T, path string) {
	_, ledger, p := fixtureAt(t, path)
	ctx := t.Context()
	c := ledger.Catalog
	store := c.Triggers
	timer, err := store.Edit(ctx, trigger.Trigger{Project: "demo", TriggerSpec: orchestration.TriggerSpec{
		Name: "hourly", Kind: "interval", Every: "1h", Pipeline: "a", Missed: "all", Limit: 3,
	}}, "save")
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMicro(timer.NextAt).Add(8760 * time.Hour)
	for range 2 {
		next, err := store.Advance(ctx, now)
		if err != nil || !next.Equal(now.Add(time.Hour)) {
			t.Fatalf("next=%v: %v", next, err)
		}
	}
	items, err := store.History(ctx, timer.ID)
	if err != nil || len(items) != 3 {
		t.Fatalf("catch-up: %+v %v", items, err)
	}
	for i, d := range items {
		if d.ScheduledAt != now.Add(-time.Duration(i)*time.Hour).UnixMicro() {
			t.Fatal(d)
		}
	}
	p.Pipelines["a"].Sources["job.ts"] += "\n// next version"
	refs, err := c.Publish(ctx, p, "published")
	if err != nil {
		t.Fatal(err)
	}
	w, err := store.Pending(ctx)
	if err != nil || w.ID != items[2].ID || w.Revision == refs["a"] {
		t.Fatalf("lost pin or delivery order: %+v %v", w, err)
	}
	plan, err := c.Prepare(ctx, "demo", "a", catalog.Parameters{Revision: w.Revision}, true, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	plan.Delivery = &w
	submit := func(id string) error { return ledger.Submit(ctx, id, "profile", []byte("body"), "normal", plan) }
	paused, err := store.Edit(ctx, timer, "pause")
	if err != nil || paused.NextAt != 0 {
		t.Fatal(paused, err)
	}
	if _, err = store.Edit(ctx, timer, "resume"); !errors.Is(err, trigger.ErrConflict) {
		t.Fatal(err)
	}
	if err = submit("run"); !errors.Is(err, trigger.ErrConflict) {
		t.Fatalf("paused delivery committed: %v", err)
	}
	if _, err = store.Pending(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if _, err = store.Edit(ctx, paused, "resume"); err != nil {
		t.Fatal(err)
	}
	if err = submit("run"); err != nil {
		t.Fatal(err)
	}
	if err = submit("duplicate"); !errors.Is(err, trigger.ErrConflict) {
		t.Fatalf("duplicate admission: %v", err)
	}
	if list, err := ledger.Saved(ctx, "profile"); err != nil || len(list) != 1 || list[0].ID != "run" {
		t.Fatalf("inbox %+v %v", list, err)
	}
	if _, err = store.Replay(ctx, timer.ID, w.ID); err != nil {
		t.Fatal(err)
	}
	if err = store.Expire(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	items, err = store.History(ctx, timer.ID)
	if err != nil || len(items) != 3 {
		t.Fatal(items, err)
	}
	for _, d := range items {
		if d.Status != "pending" || d.Revision != w.Revision {
			t.Fatal(d)
		}
	}
}

func TestCompletionCreationAtTerminalCommit(t *testing.T) {
	testCompletion(t, filepath.Join(t.TempDir(), "history.db"))
}

func testCompletion(t *testing.T, path string) {
	db, ledger, _ := fixtureAt(t, path)
	ctx := t.Context()
	c := ledger.Catalog
	store := c.Triggers
	tr := trigger.Trigger{Project: "demo", TriggerSpec: orchestration.TriggerSpec{Name: "after", Kind: "completion", Source: "a", Pipeline: "b", Event: "success"}}
	if _, err := store.Edit(ctx, tr, "save"); err != nil {
		t.Fatal(err)
	}
	tr.Source, tr.Pipeline, tr.Name, tr.Paused = "b", "a", "reverse", true
	if _, err := store.Edit(ctx, tr, "save"); err == nil {
		t.Fatal("cycle through paused trigger")
	}
	for _, status := range []string{"passed", "failed", "canceled", "pre-start"} {
		plan, err := c.Prepare(ctx, "demo", "a", catalog.Parameters{}, true, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err = ledger.Submit(ctx, status, "profile", []byte("body"), "normal", plan); err != nil {
			t.Fatal(err)
		}
		if status == "pre-start" {
			err = ledger.Fail(ctx, status, errors.New("initialization error"))
		} else {
			if err = db.Append(ctx, status, 0, engine.Event{Kind: engine.Started}); err != nil {
				t.Fatal(err)
			}
			end := engine.Event{At: time.Now().UnixMicro(), Kind: engine.Finished}
			if status == "failed" {
				end.Failure = "failed"
			}
			if status == "canceled" {
				end.Kind = engine.Waiting
				if err = db.Append(ctx, status, 1, end); err != nil {
					t.Fatal(err)
				}
				_, err = db.RequestCancel(ctx, status, 0)
			} else {
				err = db.Append(ctx, status, 1, end)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		w, err := store.Pending(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, match, err := store.Evaluate(ctx, w.Trigger, w.Event)
		if err != nil || match != (status == "passed") {
			t.Fatalf("%s: %v %v %s", status, match, err, w.Event)
		}
		if err = store.Reject(ctx, w, "filtered", ""); err != nil {
			t.Fatal(err)
		}
		if _, err = store.Pending(ctx); !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
	}
	// A diagnostic that fails before Started must still be inspectable, but
	// must never trigger the normal downstream pipeline.
	launch, err := c.Prepare(ctx, "demo", "a", catalog.Parameters{}, true, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	who, err := ledger.Access.Run(ctx, "passed")
	if err != nil {
		t.Fatal(err)
	}
	diag := &engine.Rerun{Source: "passed", Root: "passed", Mode: "selected", Steps: []engine.ID{2}, Only: true}
	if err := ledger.SubmitAs(ctx, "diag", "profile", []byte("body"), "normal", launch, who, diag); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Fail(ctx, "diag", errors.New("initialization error")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LaunchFailure(ctx, "diag"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pending(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unexpected completion from diagnostic: %v", err)
	}
}

func publishHooks(t *testing.T, c *catalog.Store, job, rules string) string {
	t.Helper()
	dir := t.TempDir()
	config := `import {project,webhook} from "@nebula/sdk/project"
	import job from "./job.ts"
	export default project({name:"hooks",pipelines:{job},triggers:{` + rules + `}})`
	for name, source := range map[string]string{"job.ts": job, "nebula.ts": config} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0600); err != nil {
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

func TestCodeTriggerReconciliationPinsPendingCallbacks(t *testing.T) {
	testCodeTrigger(t, filepath.Join(t.TempDir(), "history.db"))
}

func testCodeTrigger(t *testing.T, path string) {
	_, ledger, _ := fixtureAt(t, path)
	ctx := t.Context()
	c := ledger.Catalog
	store := c.Triggers
	const job = `import {pipeline,input} from "@nebula/sdk"
	export default pipeline("job",async p=>p,{inputs:{msg:input.string()}})`
	code := func(prefix string) string {
		return `release:webhook(job,{secretEnv:"HOOK_SECRET",authentication:"hmac",
			input:e=>({msg:"` + prefix + `"+e.body.version})})`
	}
	get := func() trigger.Trigger {
		t.Helper()
		items, err := store.List(ctx)
		if err != nil || len(items) != 1 {
			t.Fatal(items, err)
		}
		return items[0]
	}
	publishHooks(t, c, job, code("v"))
	tr := get()
	if tr.Owner != "code" || !tr.Dynamic {
		t.Fatal(tr)
	}
	if _, err := store.Edit(ctx, tr, "delete"); !errors.Is(err, trigger.ErrOwner) {
		t.Fatal(err)
	}
	body := []byte(`{"body":{"version":"1"}}`)
	first, duplicate, err := store.Receive(ctx, tr, "one", body)
	if err != nil || duplicate {
		t.Fatal(first, duplicate, err)
	}
	if id, duplicate, err := store.Receive(ctx, tr, "one", []byte(`{}`)); err != nil || !duplicate || id != first {
		t.Fatal(id, duplicate, err)
	}
	if _, err := store.Edit(ctx, tr, "pause"); err != nil {
		t.Fatal(err)
	}
	publishHooks(t, c, job, code("new-"))
	next := get()
	if !next.Paused || next.ID != tr.ID {
		t.Fatal(next)
	}
	if _, err := store.Edit(ctx, next, "resume"); err != nil {
		t.Fatal(err)
	}
	w, err := store.Pending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		trigger trigger.Trigger
		want    string
	}{{w.Trigger, `{"msg":"v1"}`}, {get(), `{"msg":"new-1"}`}} {
		out, match, err := store.Evaluate(ctx, tt.trigger, body)
		if err != nil || !match || string(out) != tt.want {
			t.Fatalf("expected %s, got %s %v %v", tt.want, out, match, err)
		}
	}
	publishHooks(t, c, job, "")
	if _, err := store.Get(ctx, tr.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if _, err := store.Pending(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestMappingUsesDefaultsOfSelectedRevision(t *testing.T) {
	_, ledger, _ := fixture(t)
	ctx := t.Context()
	c := ledger.Catalog
	job := func(mode string) string {
		return `import {pipeline,input} from "@nebula/sdk"
		export default pipeline("job", p=>p, {inputs:{mode:input.string({default:"` + mode + `"})}})`
	}
	old := publishHooks(t, c, job("old"), "")
	publishHooks(t, c, job("new"), `hook:webhook(job,{secretEnv:"KEY",revision:"`+old+`",input:e=>({mode:e.body.mode})})`)
	list, err := c.Triggers.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	if _, _, err = c.Triggers.Receive(ctx, list[0], "", []byte(`{"body":{}}`)); err != nil {
		t.Fatal(err)
	}
	w, err := c.Triggers.Pending(ctx)
	if err != nil || w.Revision != old {
		t.Fatal(w, err)
	}
	input, matched, err := c.Triggers.Evaluate(ctx, w.Trigger, w.Event)
	if err != nil || !matched {
		t.Fatal(matched, err)
	}
	plan, err := c.Prepare(ctx, w.Trigger.Project, w.Trigger.Pipeline, catalog.Parameters{Revision: w.Revision, Input: input}, true, time.Minute)
	if err != nil || plan.Program.Input != `{"mode":"old"}` {
		t.Fatalf("expected the pinned default, got %+v: %v", plan, err)
	}
}

func BenchmarkFutureSchedules(b *testing.B) {
	_, ledger, _ := fixture(b)
	ctx := b.Context()
	store := ledger.Catalog.Triggers
	for i := range 10_000 {
		_, err := store.Edit(ctx, trigger.Trigger{Project: "demo", TriggerSpec: orchestration.TriggerSpec{
			Name: fmt.Sprintf("timer-%d", i), Pipeline: "a", Kind: "interval", Every: "1h",
		}}, "save")
		if err != nil {
			b.Fatal(err)
		}
	}
	for b.Loop() {
		if _, err := store.Advance(ctx, time.Now()); err != nil {
			b.Fatal(err)
		}
	}
}
