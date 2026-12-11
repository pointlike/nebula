package project

import (
	"encoding/json"
	"reflect"
	"testing"

	"nebula/internal/orchestration"
)

func TestSignalRoutesDerivedFromProject(t *testing.T) {
	dir := configDir(t, `import {source} from "@nebula/sdk/project"
	import {signal} from "@nebula/sdk/events"
	const finished = signal("tests.completed", () => { throw Error("not a source decoder") })
	const feed = source({secretEnv:"KEY",events:["tests.finished"]})
	export default project({name:"app",pipelines:{ci:build},sources:{feed},
		signals:{results:feed.route("tests.finished",build,finished)},
		triggers:{audit:feed.on("tests.finished",build,{input:{ref:"main"}})}
	})`)
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var published Project
	if err := json.Unmarshal(wire, &published); err != nil {
		t.Fatal(err)
	}
	sources, rules, err := published.Definitions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]orchestration.SignalRoute{
		"tests.finished": {Name: "results", Pipeline: "ci", Signal: "tests.completed"},
	}
	if len(sources) != 1 || sources[0].Dynamic || !reflect.DeepEqual(sources[0].Signals, want) ||
		len(rules) != 1 || rules[0].Name != "audit" || rules[0].Stream != "feed" {
		t.Fatalf("unexpected routes: %+v %+v", sources, rules)
	}
}

func TestInvalidSignalRoutes(t *testing.T) {
	const prefix = `import {source} from "@nebula/sdk/project"
	import {signal} from "@nebula/sdk/events"
	const done = signal("done", raw=>raw)
	const feed = source({secretEnv:"KEY",events:["push"]})
	const other = source({secretEnv:"OTHER"})
	export default project({name:"app",pipelines:{build},sources:{feed},signals:{`
	for _, invalid := range []string{
		`a:feed.route("push",build,done),b:feed.route("push",build,done)`,
		`a:feed.route("push",build,"done")`,
		`a:feed.route("push",build,Object.assign(()=>{},{signalName:"bad name"}))`,
		`a:feed.route("push",build,done,()=>null)`,
		`a:feed.route("tag",build,done)`,
		`a:other.route("push",build,done)`,
		`a:feed.on("push",build)`,
	} {
		if _, err := Load(configDir(t, prefix+invalid+`}})`)); err == nil {
			t.Errorf("accepted invalid signal route: %s", invalid)
		}
	}
}

func TestSavedSourceBeforeSignals(t *testing.T) {
	// Published with the pre-signal SDK. Both new events and pending
	// subscriptions must still evaluate the same pinned code after upgrade.
	s := orchestration.Snapshot{
		Entry:  "nebula.ts",
		Digest: "07546a46f729c350ba5d1982e5e8b9108626de09d61a84dd520c96b977fc5210",
		Sources: map[string]string{
			"nebula.ts": `import { project, source } from "@nebula/sdk/project"
import build from "./build.ts"
const feed = source({secretEnv:"KEY", events:{push:raw=>({ref:raw.branch})}})
export default project({name:"app",pipelines:{build},sources:{feed},triggers:{
  hook:feed.on("push",build,{input:e=>e.ref})
}})`,
			"build.ts": `import { pipeline } from "@nebula/sdk"
export default pipeline("build", () => {})`,
		},
	}
	ctx := t.Context()
	if _, err := s.PinProject(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := s.NormalizeSource(ctx, "feed", json.RawMessage(`{"type":"push","data":{"branch":"main"}}`))
	if err != nil || string(got) != `{"type":"push","data":{"ref":"main"}}` {
		t.Fatalf("saved decoder: %s %v", got, err)
	}
	input, matched, err := s.EvaluateTrigger(ctx, "hook", got)
	if err != nil || !matched || string(input) != `"main"` {
		t.Fatalf("saved subscription: %s %v %v", input, matched, err)
	}
}
