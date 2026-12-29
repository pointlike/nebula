package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"nebula/internal/catalog"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/project"
	"nebula/internal/trigger"
)

func sourceCoordinator(t *testing.T) *coordinator {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "test.db")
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
	cfg, err := config("")
	if err != nil {
		t.Fatal(err)
	}
	return &coordinator{ctx: ctx, ledger: ledger, store: db, timeout: time.Minute, cfg: cfg}
}

func publishSources(t *testing.T, c *coordinator, code string) []trigger.Source {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{"nebula.ts": code, "job.ts": catalogEntry} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ledger.Catalog.Publish(t.Context(), p, "published"); err != nil {
		t.Fatal(err)
	}
	sources, err := c.ledger.Catalog.Triggers.Sources(t.Context())
	if err != nil || len(sources) == 0 {
		t.Fatal(sources, err)
	}
	return sources
}

func TestSourceIngress(t *testing.T) {
	ctx := t.Context()
	t.Setenv("UPLOAD", "publish-only")
	t.Setenv("PROVIDER", "mac-key")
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
	c := sourceCoordinator(t)
	c.cfg.MaxPendingEvents = 1
	sources := publishSources(t, c, code)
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
	store := c.ledger.Catalog.Triggers
	if len(sources) != 2 {
		t.Fatal(sources)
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

func sourceSender(t *testing.T, c *coordinator, src trigger.Source, headers http.Header) func(string, int) trigger.Receipt {
	t.Helper()
	ingress := http.NewServeMux()
	c.sourceRoutes(http.NewServeMux(), ingress)
	path := "/v1/sources/" + src.ID + "/events"
	if src.Kind == "webhook" {
		path = "/v1/sources/" + src.ID + "/webhook"
	}
	return func(body string, want int) trigger.Receipt {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), "POST", path, strings.NewReader(body))
		r.Header = headers
		w := httptest.NewRecorder()
		ingress.ServeHTTP(w, r)
		if w.Code != want || want == 503 && w.Header().Get("Retry-After") != "1" {
			t.Fatalf("want %d, got %d %v: %s", want, w.Code, w.Header(), w.Body)
		}
		var receipt trigger.Receipt
		if want == 202 && (json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt.ReceiptID == "") {
			t.Fatalf("invalid receipt: %s", w.Body)
		}
		return receipt
	}
}

func TestWebhookReceiptAfterRepublish(t *testing.T) {
	ctx := t.Context()
	t.Setenv("FIRST", "old")
	t.Setenv("SECOND", "current")
	c := sourceCoordinator(t)
	store := c.ledger.Catalog.Triggers
	const code = `import {project,defineWebhookProvider} from "@nebula/sdk/project"
	import job from "./job.ts"
	const hook=defineWebhookProvider({
	  name:"Acme",authentication:"bearer",deliveryId:"X-ID",eventType:"X-Kind",headers:["X-Org"],
	  normalize:({body})=>({type:"ready",data:body})
	})({secretEnv:"FIRST"})
	export default project({name:"ops",pipelines:{job},sources:{hook},triggers:{ready:hook.on("ready",job)}})`
	hook := publishSources(t, c, code)[0]
	headers := http.Header{"Authorization": {"Bearer old"}, "X-Kind": {"push"}, "X-Org": {"original"}, "X-Team": {"new"}}
	headers.Set("X-ID", "delivery")
	send := sourceSender(t, c, hook, headers)
	const body = `{"text":"<ok>"}`
	accepted := send(body, 202)
	work, err := store.Pending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Reject(ctx, work, "filtered", ""); err != nil {
		t.Fatal(err)
	}
	// The last delivery released the payload. The receipt still pins the original selection.
	check := func() {
		t.Helper()
		if got := send(body, 202); got.Status != "duplicate" || got.ReceiptID != accepted.ReceiptID {
			t.Fatal("lost original receipt", got)
		}
	}
	publishSources(t, c, strings.Replace(code, `["X-Org"]`, `["X-Org","X-Team"]`, 1))
	check()
	headers.Add("X-Team", "second")
	check() // newly selected headers cannot invalidate the old delivery
	headers.Set("X-Team", "new")

	changed := strings.NewReplacer(`"FIRST"`, `"SECOND"`, `"X-Kind"`, `"X-Event"`, `["X-Org"]`, `[]`).Replace(code)
	current := publishSources(t, c, changed)[0]
	send(body, 401)
	headers.Set("Authorization", "Bearer current")
	if err := store.PauseSource(ctx, current.ID, current.Version, true); err != nil {
		t.Fatal(err)
	}
	check()
	send(`{"text":"changed"}`, 409)
	headers.Set("X-Org", "changed")
	send(body, 409)
	headers.Set("X-Org", "original")
	headers.Set("X-Kind", "changed")
	send(body, 409)
	headers.Del("X-Kind")
	send(body, 409)
	events, err := store.SourceHistory(ctx, hook.ID)
	if err != nil || len(events) != 1 || events[0].Duplicates != 3 || len(events[0].Deliveries) != 1 {
		t.Fatal(events, err)
	}

	if err := store.PauseSource(ctx, current.ID, current.Version+1, false); err != nil {
		t.Fatal(err)
	}
	if err := store.Expire(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	send(body, 400) // the new event header is required for new receipts
	headers.Set("X-Event", "push")
	if got := send(body, 202); got.Status != "accepted" || got.ReceiptID == accepted.ReceiptID {
		t.Fatal("expired receipt reused", got)
	}
}

func signalSource(t *testing.T) (*coordinator, trigger.Source) {
	t.Helper()
	t.Setenv("FEED", "upload")
	c := sourceCoordinator(t)
	src := publishSources(t, c, `import {project,source} from "@nebula/sdk/project"
	import {signal} from "@nebula/sdk/events"
	import job from "./job.ts"
	const feed=source({secretEnv:"FEED"})
	export default project({name:"ops",pipelines:{job},sources:{feed},
	  signals:{notify:feed.route("done",job,signal("result",x=>x))},triggers:{audit:feed.on("done",job)}})`)[0]
	plan, err := c.ledger.Catalog.Prepare(t.Context(), "ops", "job", catalog.Parameters{}, true, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ledger.Submit(t.Context(), "run", "profile", []byte("body"), "normal", plan); err != nil {
		t.Fatal(err)
	}
	return c, src
}

func TestSourceSignalBeforeStarted(t *testing.T) {
	ctx := t.Context()
	c, src := signalSource(t)
	send := sourceSender(t, c, src, http.Header{"Authorization": {"Bearer upload"}})
	const event = `{"id":"delivery","type":"done","data":{"runId":"run","key":"k","data":null}}`
	send(strings.Replace(event, `"run"`, `"missing"`, 1), 422)
	send(event, 503)
	store := c.ledger.Catalog.Triggers
	if rows, err := store.SourceHistory(ctx, src.ID); err != nil || len(rows) != 0 {
		t.Fatal("receipt before start", rows, err)
	}
	if err := c.store.Append(ctx, "run", 0, engine.Event{Kind: engine.Started, At: time.Now().UnixMicro()}); err != nil {
		t.Fatal(err)
	}
	first, retry := send(event, 202), send(event, 202)
	if first.Status != "accepted" || retry.Status != "duplicate" || retry.ReceiptID != first.ReceiptID {
		t.Fatal(first, retry)
	}
	if rows, err := store.SourceHistory(ctx, src.ID); err != nil || len(rows) != 1 || rows[0].Duplicates != 1 || len(rows[0].Deliveries) != 1 {
		t.Fatal(rows, err)
	}
	var id string
	err := c.ledger.AdminReader().QueryRowContext(ctx, `SELECT id FROM signals WHERE run='run' AND name='result' AND key='k'`).Scan(&id)
	if err != nil || id != first.ReceiptID {
		t.Fatal(id, err)
	}
}

func TestSourceSignalFailedLaunch(t *testing.T) {
	c, src := signalSource(t)
	send := sourceSender(t, c, src, http.Header{"Authorization": {"Bearer upload"}})
	if err := c.ledger.Fail(t.Context(), "run", context.DeadlineExceeded); err != nil {
		t.Fatal(err)
	}
	send(`{"id":"delivery","type":"done","data":{"runId":"run","key":"k","data":null}}`, 422)
}

func TestSourceSignalHTMLBoundary(t *testing.T) {
	ctx := t.Context()
	c, src := signalSource(t)
	send := sourceSender(t, c, src, http.Header{"Authorization": {"Bearer upload"}})
	if err := c.store.Append(ctx, "run", 0, engine.Event{Kind: engine.Started, At: time.Now().UnixMicro()}); err != nil {
		t.Fatal(err)
	}
	data := `"<é>` + strings.Repeat("&", (64<<10)-6) + `"`
	over := `"x` + data[1:]
	const prefix = `{"id":"delivery","type":"done","data":{"runId":"run","key":"k","data":`
	send(prefix+over+`}}`, 422)
	receipt := send(prefix+data+`}}`, 202)
	// Retrying the inbox message directly must see the exact same bytes.
	m := history.Signal{Run: "run", Name: "result", Key: "k", ID: receipt.ReceiptID, Data: json.RawMessage(data)}
	if duplicate, err := c.store.SendSignal(ctx, m); err != nil || !duplicate {
		t.Fatal("direct retry", duplicate, err)
	}
	m.Data = json.RawMessage(over)
	if _, err := c.store.SendSignal(ctx, m); !errors.Is(err, history.ErrSignalLimit) {
		t.Fatal("direct limit", err)
	}
	// Existing producer receipts hash the HTML-escaped {type,data} envelope.
	var old trigger.Event
	if err := json.Unmarshal([]byte(prefix+data+`}}`), &old); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	var digest string
	err = c.ledger.AdminReader().QueryRowContext(ctx, `SELECT digest FROM source_events WHERE receipt=?`, receipt.ReceiptID).Scan(&digest)
	if err != nil || digest != fmt.Sprintf("%x", sha256.Sum256(raw)) {
		t.Fatal("receipt digest changed", digest, err)
	}
}
