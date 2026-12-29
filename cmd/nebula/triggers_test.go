package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nebula/internal/cluster"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/project"
	"nebula/internal/trigger"
)

func TestHookDeliveryDeduplication(t *testing.T) {
	t.Setenv("HOOK_SECRET", "shared secret")
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "history.db")
	db, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	c := coordinator{ctx: ctx, ledger: ledger, timeout: time.Minute}
	store := ledger.Catalog.Triggers
	_, err = ledger.Catalog.Publish(ctx, project.Project{Name: "demo", Pipelines: map[string]orchestration.Snapshot{
		"build": {Entry: "a.ts", Sources: map[string]string{"a.ts": catalogEntry}},
	}}, "published")
	if err != nil {
		t.Fatal(err)
	}
	create := func(name, kind, auth, event string, branches ...string) trigger.Trigger {
		t.Helper()
		tr, err := store.Edit(ctx, trigger.Trigger{Project: "demo", TriggerSpec: orchestration.TriggerSpec{
			Name: name, Pipeline: "build", Kind: kind, SecretEnv: "HOOK_SECRET", Authentication: auth, Event: event, Branches: branches,
		}}, "save")
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	send := func(tr trigger.Trigger, raw string, h http.Header, want int) string {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, "POST", "/hooks/"+tr.ID, strings.NewReader(raw))
		req.SetPathValue("id", tr.ID)
		req.Header = h
		res := httptest.NewRecorder()
		c.hook(res, req)
		if res.Code != want {
			t.Errorf("%s: %d %s", tr.Name, res.Code, res.Body.String())
			return ""
		}
		if want == 503 && res.Header().Get("Retry-After") != "1" {
			t.Error("missing retry hint")
		}
		var reply struct{ DeliveryID string }
		if want == 202 && json.Unmarshal(res.Body.Bytes(), &reply) != nil {
			t.Error(res.Body.String())
		}
		return reply.DeliveryID
	}
	hook := create("notify", "webhook", "bearer", "")
	send(hook, `{}`, http.Header{}, 401)
	headers := http.Header{"Authorization": {"Bearer shared secret"}, "Idempotency-Key": {"delivery"}}
	send(hook, `{`, headers, 400)
	send(hook, strings.Repeat("x", 1<<20+1), headers, 413)
	send(trigger.Trigger{ID: "missing"}, `{}`, headers, 404)
	// Temporarily break the lookup, then restore it before retrying.
	if _, err := ledger.AdminDB().ExecContext(ctx, `ALTER TABLE triggers RENAME TO offline`); err != nil {
		t.Fatal(err)
	}
	send(hook, `{"text":"abc"}`, headers, 503)
	if _, err := ledger.AdminDB().ExecContext(ctx, `ALTER TABLE offline RENAME TO triggers`); err != nil {
		t.Fatal(err)
	}
	const n = 32
	ids := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { ids[i] = send(hook, `{"text":"abc"}`, headers, 202) })
	}
	wg.Wait()
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatal(ids)
		}
	}
	list, err := store.History(ctx, hook.ID)
	if err != nil || len(list) != 1 || list[0].Duplicates != n-1 {
		t.Fatal(list, err)
	}
	check := func(expected string) {
		t.Helper()
		w, err := store.Pending(ctx)
		if err != nil {
			t.Fatal(err)
		}
		result := c.testDelivery(ctx, w.Trigger, w.Event)
		if result.Status != expected {
			t.Fatalf("%s: %+v", w.Trigger.Name, result)
		}
		if err = store.Reject(ctx, w, "filtered", ""); err != nil {
			t.Fatal(err)
		}
	}
	check("matched")
	if _, err = store.Replay(ctx, hook.ID, ids[0]); err == nil {
		t.Fatal("retained webhook without opt-in")
	}
	gh := create("pr", "github", "hmac", "pull_request", "release/*")
	git := http.Header{}
	git.Set("X-GitHub-Delivery", "1")
	git.Set("X-GitHub-Event", "pull_request")
	body := `{"repository":{"full_name":"a/b"},"pull_request":{"head":{"sha":"abc"},"base":{"ref":"release/2026/test"}}}`
	mac := hmac.New(sha256.New, []byte("shared secret"))
	mac.Write([]byte(body))
	git.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	send(gh, body+" ", git, 401)
	send(gh, body, git, 202)
	check("matched")
	gl := create("main", "gitlab", "token", "push", "main")
	git.Set("X-Gitlab-Event", "Push Hook")
	git.Set("X-Gitlab-Event-UUID", "1")
	git.Set("X-Gitlab-Token", "shared secret")
	send(gl, `{"project":{"path_with_namespace":"a/b"},"ref":"refs/heads/feature","after":"abc"}`, git, 202)
	check("filtered")
	if _, err = store.Pending(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}
