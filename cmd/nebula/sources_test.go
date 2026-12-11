package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"nebula/internal/cluster"
	"nebula/internal/history"
	"nebula/internal/project"
	"nebula/internal/trigger"
)

func TestSourceIngress(t *testing.T) {
	ctx := t.Context()
	t.Setenv("UPLOAD", "publish-only")
	t.Setenv("PROVIDER", "mac-key")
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
	import job from "./job.ts"
	const feed=source({secretEnv:"UPLOAD",events:{"job.ready"(value){
	  if(typeof value !== "string") throw Error("sensitive decoder details")
	  return {text:value}
	}}})
	const hook=defineWebhookProvider({
	  name:"Acme",authentication:{type:"hmac",header:"X-Mac",prefix:"",encoding:"base64",timestamp:{header:"X-Time"}},
	  deliveryId:"X-ID",eventType:"X-Kind",headers:["X-Org"],
	  normalize({event,body,headers}){
	    if(event!=="push")return null
	    if(Object.keys(headers).join()!=="x-org")throw Error("unexpected headers")
	    return {type:"job.ready",data:{text:headers["x-org"]+"/"+body.ref}}
	  }
	})({secretEnv:"PROVIDER"})
	export default project({name:"ops",pipelines:{job},sources:{feed,hook},triggers:{
	  ready:feed.on("job.ready",job), push:hook.on("job.ready",job),
	  skip:hook.on("job.ready",job,{when:data=>data.text==="skip"})
	}})`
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
	cfg, err := config("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxPendingEvents = 1
	c := coordinator{ctx: ctx, ledger: ledger, timeout: time.Minute, cfg: cfg}
	admin, ingress := http.NewServeMux(), http.NewServeMux()
	c.sourceRoutes(admin, ingress)
	post := func(mux *http.ServeMux, url, data string, headers http.Header, status int) string {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, "POST", url, strings.NewReader(data))
		r.Header = headers
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, r)
		body := res.Body.String()
		if res.Code != status || strings.Contains(body, "sensitive") {
			t.Fatalf("%s: expected %d, got %d: %s", url, status, res.Code, body)
		}
		if (status == 429 || status == 503) && res.Header().Get("Retry-After") == "" {
			t.Fatal("missing backpressure hint")
		}
		return body
	}
	store := ledger.Catalog.Triggers
	sources, err := store.Sources(ctx)
	if err != nil || len(sources) != 2 {
		t.Fatal(sources, err)
	}
	feed, hook := sources[0], sources[1]
	url := "/v1/sources/" + feed.ID + "/events"
	token := http.Header{"Authorization": {"Bearer publish-only"}}
	const event = `{"id":"one","type":"job.ready","data":"hello"}`
	post(ingress, url, event, nil, 401)
	post(ingress, "/api/sources/"+feed.ID+"/pause", `{}`, token, 404)
	post(ingress, "/v1/sources/"+hook.ID+"/events", event, token, 404)
	post(ingress, url, strings.Repeat(" ", 1<<20)+event, token, 413)
	for _, invalid := range []string{
		`{"type":"job.ready","data":"hello"}`, `{"id":"one","type":"job.ready"}`,
		`{"id":"one","type":"job.ready","data":"hello","pipeline":"other"}`,
		`{"id":"one","type":"job.ready","data":"hello","i\u0064":"two"}`,
		`{"id":"one","type":"job.ready","Data":"hello"}`, event + event, `null`,
	} {
		post(ingress, url, invalid, token, 400)
	}
	post(ingress, url, `{"id":"one","type":"unknown","data":"a"}`, token, 422)
	post(ingress, url, `{"id":"one","type":"job.ready","data":false}`, token, 422)
	var accepted, duplicate trigger.Receipt
	if json.Unmarshal([]byte(post(ingress, url, event, token, 202)), &accepted) != nil || accepted.Status != "accepted" || accepted.ReceiptID == "" {
		t.Fatal(accepted)
	}
	post(ingress, url, strings.Replace(event, "hello", "world", 1), token, 409)
	second := strings.Replace(event, "one", "two", 1)
	post(ingress, url, second, token, 429)
	pause := "/api/sources/" + feed.ID + "/pause"
	post(admin, pause, `{"version":1}`, nil, 200)
	post(admin, pause, `{"version":1}`, nil, 409)
	post(ingress, url, second, token, 503)
	if json.Unmarshal([]byte(post(ingress, url, event, token, 202)), &duplicate) != nil || duplicate.Status != "duplicate" || duplicate.ReceiptID != accepted.ReceiptID {
		t.Fatal(duplicate)
	}
	url = "/v1/sources/" + hook.ID + "/webhook"
	const body = `{ "ref" : "main" }`
	headers := http.Header{"X-Kind": {"push"}, "X-Org": {"team"}, "Authorization": {"unrelated"}}
	sign := func(at time.Time) {
		timestamp := strconv.FormatInt(at.Unix(), 10)
		mac := hmac.New(sha256.New, []byte("mac-key"))
		mac.Write([]byte(timestamp + "." + body))
		headers.Set("X-Mac", base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		headers.Set("X-Time", timestamp)
	}
	now := time.Now()
	sign(now.Add(-time.Hour))
	post(ingress, url, body, headers, 401)
	headers.Set("X-Time", strconv.FormatInt(now.Unix(), 10))
	post(ingress, url, body, headers, 401)
	sign(now.Add(time.Hour))
	post(ingress, url, body, headers, 401)
	sign(now)
	post(ingress, url, body+" ", headers, 401)
	post(ingress, url, body, headers, 400)
	headers.Set("X-ID", "ignore")
	headers.Set("X-Kind", "ping")
	post(ingress, url, body, headers, 202)
	headers.Set("X-ID", "one")
	headers.Set("X-Kind", "push")
	headers.Add("X-Org", "second")
	post(ingress, url, body, headers, 400)
	headers.Set("X-Org", "team")
	post(ingress, url, body, headers, 202)
	sign(now.Add(time.Second))
	post(ingress, url, body, headers, 202)
	preview := post(admin, "/api/sources/"+hook.ID+"/test",
		`{"payload":{"event":"push","headers":{"x-org":"team","X-Mac":"ignored"},"body":`+body+`}}`, nil, 200)
	if !strings.Contains(preview, `"input":{"text":"team/main"}`) || !strings.Contains(preview, `"status":"filtered"`) {
		t.Fatal(preview)
	}
	for _, want := range []string{`{"text":"hello"}`, `{"text":"team/main"}`, ""} {
		w, err := store.Pending(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got := c.testDelivery(ctx, w.Trigger, w.Event)
		if got.Error != "" || string(got.Input) != want || (got.Status == "filtered") != (want == "") {
			t.Fatal(got.Status, got.Error, string(got.Input))
		}
		if err := store.Reject(ctx, w, "filtered", ""); err != nil {
			t.Fatal(err)
		}
	}
	events, err := store.SourceHistory(ctx, hook.ID)
	if err != nil || len(events) != 2 || events[0].Duplicates != 1 || len(events[0].Deliveries) != 2 || events[1].Status != "ignored" {
		t.Fatal(events, err)
	}
}
