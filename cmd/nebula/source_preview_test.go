package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/cluster"
	"nebula/internal/history"
	"nebula/internal/project"
)

func TestNormalizedSourcePreview(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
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
	const code = `import {project,source,defineWebhookProvider} from "@nebula/sdk/project"
	import {signal} from "@nebula/sdk/events"
	import job from "./job.ts"
	const feed = source({secretEnv:"FEED",events:{done(raw){
		if (typeof raw !== "string") throw Error("expected raw string")
		return {text:raw}
	}}})
	const hook = defineWebhookProvider({
		name:"provider",authentication:"hmac",deliveryId:"X-ID",eventType:"X-Type",
		normalize:({event,body})=>({type:"done",data:{text:event+":"+body.value}})
	})({secretEnv:"HOOK"})
	export default project({name:"ops",pipelines:{job},sources:{feed,hook},
		signals:{notify:hook.route("review",job,signal("reviewed",x=>x))},
		triggers:{one:feed.on("done",job),two:hook.on("done",job,{input:d=>({text:"mapped:"+d.text})})}
	})`
	for name, content := range map[string]string{"nebula.ts": code, "job.ts": catalogEntry} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Catalog.Publish(ctx, p, "published"); err != nil {
		t.Fatal(err)
	}
	c := coordinator{ctx: ctx, ledger: ledger, timeout: time.Minute}
	admin := http.NewServeMux()
	c.sourceRoutes(admin, http.NewServeMux())
	store := ledger.Catalog.Triggers
	sources, err := store.Sources(ctx)
	if err != nil || len(sources) != 2 {
		t.Fatal(sources, err)
	}
	feed, hook := sources[0].ID, sources[1].ID
	check := func(id, body, status, want string) {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, "POST", "/api/sources/"+id+"/test", strings.NewReader(body))
		w := httptest.NewRecorder()
		admin.ServeHTTP(w, r)
		var out struct{ Status string }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Status != status || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%s: expected %s %s, got %d: %s", body, status, want, w.Code, w.Body)
		}
	}
	const retained = `{"normalized":true,"payload":{"type":"done","data":{"text":"saved"}}}`
	check(feed, retained, "matched", `"input":{"text":"saved"}`)
	check(hook, retained, "matched", `"input":{"text":"mapped:saved"}`)
	check(feed, `{"payload":{"type":"done","data":"incoming"}}`, "matched", `"input":{"text":"incoming"}`)
	check(hook, `{"payload":{"event":"push","body":{"value":"raw"}}}`, "matched", `"input":{"text":"mapped:push:raw"}`)
	check(feed, `{"normalized":true,"payload":{"type":"unknown","data":false}}`, "invalid", `"results":[]`)
	check(hook, `{"normalized":true,"payload":{"type":"done","body":{}}}`, "invalid", `"results":[]`)
	check(hook, `{"normalized":true,"payload":{"type":"review","data":{"runId":"missing","data":null}}}`, "invalid", `"results":[]`)
	check(hook, `{"normalized":true,"payload":{"type":"review","data":{"runId":"missing","key":"legal","data":false}}}`, "matched", `"signal":"reviewed"`)
	for _, src := range sources {
		if items, err := store.SourceHistory(ctx, src.ID); err != nil || len(items) != 0 {
			t.Fatal(items, err)
		}
	}
}
