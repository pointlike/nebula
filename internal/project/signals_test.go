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
