package project

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"nebula/internal/orchestration"
)

func TestSourcesExample(t *testing.T) {
	ctx := t.Context()
	p, err := Load(filepath.Join("..", "..", "examples", "sources"))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Config.Sources) != 4 || p.Config.Sources["forge.ts"] == "" || len(p.Pipelines["build"].Sources) != 1 {
		t.Fatal("adapter should be captured only in the project closure")
	}
	wire, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var published Project
	if err := json.Unmarshal(wire, &published); err != nil {
		t.Fatal(err)
	}
	sources, rules, err := published.Definitions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []orchestration.SourceSpec{
		{Name: "releases", Kind: "external", SecretEnv: "RELEASE_KEY", Authentication: "bearer",
			Events: []string{"release.published"}, Dynamic: true},
		{Name: "repo", Kind: "webhook", Provider: "Forge", SecretEnv: "FORGE_KEY", Authentication: "hmac",
			Header: "X-Forge-Signature", Prefix: "sha256=", Encoding: "hex", DeliveryHeader: "X-Forge-Delivery",
			EventHeader: "X-Forge-Event", Headers: []string{"X-Forge-Repository"}, Dynamic: true},
	}
	if !reflect.DeepEqual(sources, want) {
		t.Fatalf("sources: %+v", sources)
	}
	if len(rules) != 3 || rules[0].Name != "announce" || rules[0].Stream != "releases" ||
		rules[0].Kind != "subscription" || rules[0].Event != "release.published" || rules[0].Source != "" ||
		rules[0].Input != nil || rules[0].Dynamic || !rules[1].Dynamic || !rules[2].Dynamic || rules[2].Stream != "repo" {
		t.Fatalf("subscriptions: %+v", rules)
	}
	s := published.Config
	event, err := s.NormalizeSource(ctx, "releases", json.RawMessage(`{"type":"release.published","data":{"version":"6.17","extra":true}}`))
	if err != nil || string(event) != `{"type":"release.published","data":{"version":"6.17"}}` {
		t.Fatalf("release: %s %v", event, err)
	}
	for name, want := range map[string]string{"announce": `{"version":"6.17"}`, "stable": `{"revision":"v6.17"}`, "push": ""} {
		got, matched, err := s.EvaluateTrigger(ctx, name, event)
		if err != nil || matched != (want != "") || string(got) != want {
			t.Errorf("%s: %s %v %v", name, got, matched, err)
		}
	}
	event, err = s.NormalizeSource(ctx, "repo", json.RawMessage(`{"event":"push","headers":{"x-forge-repository":"org/repo"},"body":{"after":"abc"}}`))
	if err != nil {
		t.Fatal(err)
	}
	got, matched, err := s.EvaluateTrigger(ctx, "push", event)
	if err != nil || !matched || string(got) != `{"revision":"abc"}` {
		t.Fatalf("push: %s %v %v", got, matched, err)
	}
	ignored, err := s.NormalizeSource(ctx, "repo", json.RawMessage(`{"event":"ping","body":{},"headers":{}}`))
	if err != nil || ignored != nil {
		t.Fatalf("ignored: %s %v", ignored, err)
	}
	for _, tc := range []struct{ name, raw string }{
		{"missing", `{"type":"push","data":0}`},
		{"repo", `{"event":"push","headers":{},"body":{"after":"abc"}}`},
		{"releases", `{"type":"release.published","data":{"version":1}}`},
		{"releases", `{"type":"release.unknown","data":{"version":"abc"}}`},
		{"releases", `{"type":"release.published"}`},
	} {
		if _, err := s.NormalizeSource(ctx, tc.name, json.RawMessage(tc.raw)); err == nil {
			t.Errorf("accepted %s: %s", tc.name, tc.raw)
		}
	}
	s.Sources["forge.ts"] += "\nthrow new Error('changed adapter')"
	if _, err := s.NormalizeSource(ctx, "repo", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("changed program: %v", err)
	}
}

func TestStaticSourceAndSubscriptionOptions(t *testing.T) {
	ctx := t.Context()
	dir := configDir(t, `import {source} from "@nebula/sdk/project"
	const feed = source({secretEnv:"SOURCE_KEY",events:["update"]})
	export default project({name:"app",pipelines:{build},sources:{feed},triggers:{
		fixed:feed.on("update", build, {input:{ref:"fixed"},keepPayload:true}),
		branch:feed.on("update", build, {when:d=>d.ref === "main",revision:"a".repeat(64)})
	}})`)
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	sources, rules, err := p.Definitions(ctx)
	if err != nil || len(sources) != 1 || sources[0].Dynamic || len(rules) != 2 || rules[0].Dynamic ||
		!rules[0].KeepPayload || string(rules[0].Input) != `{"ref":"fixed"}` || !rules[1].Dynamic ||
		rules[1].Input != nil || rules[1].Revision != strings.Repeat("a", 64) {
		t.Fatalf("static source: %+v %+v %v", sources, rules, err)
	}
	for _, branch := range []string{"main", "dev"} {
		data := `{"ref":"` + branch + `"}`
		event := json.RawMessage(`{"type":"update","data":` + data + `}`)
		got, matched, err := p.Config.EvaluateTrigger(ctx, "branch", event)
		if err != nil || matched != (branch == "main") || (matched && string(got) != data) {
			t.Fatalf("branch: %s %v %v", got, matched, err)
		}
	}
}

func TestIsolatedSourceDecoders(t *testing.T) {
	dir := configDir(t, `import {defineWebhookProvider,source} from "@nebula/sdk/project"
	let calls=0
	const provider = authentication => defineWebhookProvider({
		name:"Test", deliveryId:"X-ID", authentication, headers:["X-Org"],
		normalize({body,headers}) {
			if (["process","fetch","Date","__nebulaScope","__nebulaRequest"].some(k => k in globalThis))
				throw Error("unexpected capability")
			if (++calls !== 1 || Object.keys(headers).join() !== "x-org") throw Error("leaked state or header")
			return {type:"ok",data:headers["x-org"]}
		}
	})({secretEnv:"KEY"})
	const feed = source({secretEnv:"KEY", events:{
		loop(){for(;;){}}, async invalid(){return 1}, missing(){}, nonfinite(){return {n:NaN}}
	}})
	export default project({name:"app",pipelines:{build},sources:{
		feed, hmac:provider("hmac"), bearer:provider("bearer"),
		token:provider({type:"token",header:"X-Token"}), bare:provider({type:"hmac",prefix:""})
	}})`)
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	sources, _, err := p.Definitions(t.Context())
	if err != nil || len(sources) != 5 || sources[1].Header != "X-Nebula-Signature" || sources[1].Prefix != "sha256=" ||
		sources[2].Header != "Authorization" || sources[3].Header != "X-Token" || sources[4].Prefix != "" {
		t.Fatalf("verification: %+v %v", sources, err)
	}
	for range 2 {
		raw := json.RawMessage(`{"event":"","body":{},"headers":{"Authorization":"redacted","X-Token":"redacted","X-Org":"test"}}`)
		event, err := p.Config.NormalizeSource(t.Context(), "token", raw)
		if err != nil || string(event) != `{"type":"ok","data":"test"}` {
			t.Fatalf("headers: %s %v", event, err)
		}
	}
	for _, name := range []string{"invalid", "missing", "nonfinite"} {
		if _, err := p.Config.NormalizeSource(t.Context(), "feed", json.RawMessage(`{"type":"`+name+`","data":null}`)); err == nil {
			t.Errorf("accepted non-JSON result %q", name)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := p.Config.NormalizeSource(ctx, "feed", json.RawMessage(`{"type":"loop","data":null}`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("decoder ignored deadline: %v", err)
	}
}

func TestInvalidSourceConfig(t *testing.T) {
	const imports = `import {source, defineWebhookProvider} from "@nebula/sdk/project"
	const repo = source({secretEnv:"KEY",events:["push"]})
	`
	for _, invalid := range []string{
		`import "@nebula/sdk/connector"`,
		`source({secretEnv:"KEY",secret:"plain"})`,
		`source({secretEnv:"bad key"})`,
		`repo.on("tag",build)`,
		`export default project({name:"app",pipelines:{build},sources:{repo,other:repo}})`,
		`export default project({name:"app",pipelines:{build},sources:{"bad id":repo}})`,
		`export default project({name:"app",pipelines:{build},triggers:{push:repo.on("push",build)}})`,
		`export default project({name:"app",pipelines:{build},sources:{repo},triggers:{push:repo.on("push",build,{input:{ref:2}})}})`,
		`defineWebhookProvider({name:"test",deliveryId:"x-id",authentication:"hmac",eventType:"X-Nebula-Signature",normalize:()=>null})`,
	} {
		if !strings.HasPrefix(invalid, "export default") {
			invalid += "\nexport default project({name:'app',pipelines:{build}})"
		}
		if _, err := Load(configDir(t, imports+invalid)); err == nil {
			t.Errorf("accepted invalid source: %s", invalid)
		}
	}
}

func TestSavedProjectMapper(t *testing.T) {
	// Pinned by the project SDK before shared sources. Pending deliveries
	// and replays must still run this exact version of the mapper.
	s := orchestration.Snapshot{
		Entry:  "nebula.ts",
		Digest: "584cbd583f7f1f64817b3b86d49ce94a28513a3d7cf8d3d38f8678d5df52651e",
		Sources: map[string]string{
			"nebula.ts": `import { project, webhook } from "@nebula/sdk/project"
import build from "./build.ts"
export default project({name:"app",pipelines:{build},triggers:{
  hook:webhook(build,{secretEnv:"KEY",input:e=>e.body.ref})
}})`,
			"build.ts": `import { pipeline } from "@nebula/sdk"
export default pipeline("build", () => {})`,
		},
	}
	got, matched, err := s.EvaluateTrigger(t.Context(), "hook", json.RawMessage(`{"body":{"ref":"abc"}}`))
	if err != nil || !matched || string(got) != `"abc"` {
		t.Fatalf("saved mapper: %s %v %v", got, matched, err)
	}
	if _, err := s.NormalizeSource(t.Context(), "hook", json.RawMessage(`{"body":{"ref":"abc"}}`)); err == nil {
		t.Fatal("legacy trigger used as a source")
	}
}
