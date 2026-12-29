package orchestration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"nebula/internal/admin"
	"nebula/internal/orchestration"
)

func adminFile(t *testing.T, dir, name, source string) string {
	t.Helper()
	filename := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	return filename
}

func TestEvaluateAdmin(t *testing.T) {
	dir := t.TempDir()
	adminFile(t, dir, "lib/queues.ts", `
		import {queue, type Queue} from "@nebula/sdk/admin"
		const defaults: Queue = { weight: 2, maxConcurrentRuns: 5 }
		export const ci = queue("ci", { ...defaults, description: "checks 🚀" })
	`)
	adminFile(t, dir, "lib/pools.js", `
		import {pool} from "@nebula/sdk/admin"
		export const builders = pool("builders", {description: "Linux", maxAgents: 10})
	`)
	file := adminFile(t, dir, "nebula.admin.ts", `
		import {defineAdmin, type AdminConfig} from "@nebula/sdk/admin"
		import {ci} from "./lib/queues.ts"
		import {builders} from "./lib/pools.js"
		const policy = { defaultQueue: ci, defaultPriority: "high", allowedQueues: [ci, "default"],
			allowedPools: [builders, "general"], limits: { maxTimeout: "2h", maxParallelism: 7 } } as const
		export default defineAdmin({
			queues: [ci], pools: [builders], projects: { shop: policy },
			grants: [{subject: "team:ci", role: "use", scope: "pool:" + builders.name}],
			settings: { defaultQueue: ci, defaultPriority: "normal", preemptForCritical: false,
				maxRuns: 40, maxReady: 100, maxTimeout: "3h", defaultTimeout: "5m", maxParallelism: 12,
				maxPendingEvents: 2, maxPendingBytes: 2 ** 34, auditRetentionDays: 42, deliveryRetentionDays: 7 },
			retention: { runs: "7d", logs: "24h", previews: "2h", revisions: "30d", unusedArtifacts: "1h", keepLast: 5 },
		} satisfies AdminConfig)
	`)
	got, err := orchestration.EvaluateAdmin(t.Context(), file)
	if err != nil {
		t.Fatal(err)
	}
	want := admin.Config{
		Queues: map[string]admin.Queue{"ci": {Description: "checks 🚀", Weight: 2, MaxConcurrentRuns: 5}},
		Pools:  map[string]admin.Pool{"builders": {Description: "Linux", MaxAgents: 10}},
		Projects: map[string]admin.Project{"shop": {
			DefaultQueue: "ci", DefaultPriority: "high", AllowedQueues: []string{"ci", "default"},
			AllowedPools: []string{"builders", "general"}, Limits: admin.Limits{MaxParallelism: 7, MaxTimeout: "2h"},
		}},
		Grants: []admin.Grant{{Subject: "team:ci", Role: "use", Scope: "pool:builders"}},
		Settings: &admin.Settings{
			DefaultQueue: "ci", DefaultPriority: "normal", PreemptForCritical: new(false),
			MaxRuns: 40, MaxReady: 100, MaxTimeout: "3h", DefaultTimeout: "5m", MaxParallelism: 12,
			MaxPendingEvents: 2, MaxPendingBytes: 1 << 34, AuditRetentionDays: 42, DeliveryRetentionDays: 7,
		},
		Retention: &admin.Retention{Runs: "7d", Logs: "24h", Previews: "2h", Revisions: "30d", UnusedArtifacts: "1h", KeepLast: 5},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v settings=%+v retention=%+v", got, got.Settings, got.Retention)
	}
}

func TestEvaluateAdminIsolatedJavaScript(t *testing.T) {
	dir := t.TempDir()
	adminFile(t, dir, "node_modules/@nebula/sdk/admin.js", `throw Error("shadow SDK")`)
	adminFile(t, dir, "lib/data.js", `
		import {defineAdmin} from "@nebula/sdk/admin"
		export const defaults = defineAdmin({pools: {work: {archived: true}}})
	`)
	file := adminFile(t, dir, "main.js", `
		import {defineAdmin} from "@nebula/sdk/admin"
		import {defaults} from "./lib/data.js"
		const absent = ["Date", "process", "require", "fetch", "WebSocket", "crypto", "setTimeout", "setInterval",
			"__nebulaSchedule", "__nebulaRequest", "lastRun"]
		if (Math.random || absent.some(k => k in globalThis)) throw Error("ambient capabilities")
		globalThis.lastRun = true
		export default defineAdmin({...defaults, queues: {ci: {weight: 3}}, settings: {defaultQueue: "existing"}})
	`)
	for range 2 {
		config, err := orchestration.EvaluateAdmin(t.Context(), file)
		if err != nil || config.Queues["ci"].Weight != 3 || !config.Pools["work"].Archived ||
			config.Settings == nil || config.Settings.DefaultQueue != "existing" {
			t.Fatalf("isolated JS evaluation: %+v, %v", config, err)
		}
	}
}

func TestEvaluateAdminRestrictions(t *testing.T) {
	dir := t.TempDir()
	adminFile(t, dir, "lib/target.js", `export const local = 1`)
	adminFile(t, dir, "node_modules/lib/package.json", `{"name":"lib","exports":{"nebula":"./index.js"}}`)
	adminFile(t, dir, "node_modules/lib/index.js", `export const local = 1`)
	file := adminFile(t, dir, "main.ts", `import "./lib/imports.js"
		import {defineAdmin} from "@nebula/sdk/admin"
		export default defineAdmin({settings:{maxRuns:1}})`)
	for _, statement := range []string{
		`import "node:fs"`, `import "lib"`, `import "@nebula/sdk"`, `import "@nebula/sdk/build"`,
		`import "@nebula/sdk/project"`, `import "@nebula/sdk/testing"`, `import "@nebula/sdk/steps"`,
		`import "../../outside.js"`, `import "/tmp/target.js"`, `import "../node_modules/lib/index.js"`,
		`import("./target.js")`, `require("./target.js")`, `import("./" + globalThis.name + ".js")`,
	} {
		adminFile(t, dir, "lib/imports.js", statement)
		_, err := orchestration.EvaluateAdmin(t.Context(), file)
		if err == nil || !strings.Contains(err.Error(), "lib/imports.js") {
			t.Errorf("unexpected result for %s: %v", statement, err)
		}
	}
	if _, err := orchestration.EvaluateAdmin(t.Context(), adminFile(t, dir, "wrong.json", `{}`)); err == nil {
		t.Error("accepted a non-module entry")
	}
	if err := os.Symlink(filepath.Join(dir, "lib", "target.js"), filepath.Join(dir, "alias.js")); err == nil {
		adminFile(t, dir, "lib/imports.js", `import "../alias.js"`)
		if _, err := orchestration.EvaluateAdmin(t.Context(), file); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Errorf("accepted a symlink import: %v", err)
		}
	}
}

func TestEvaluateAdminSettingsPresence(t *testing.T) {
	file := adminFile(t, t.TempDir(), "settings.js", `
		import {defineAdmin} from "@nebula/sdk/admin"
		for (const key of ["maxRuns","maxReady","maxPendingEvents","maxPendingBytes","auditRetentionDays","deliveryRetentionDays"]) {
			try { defineAdmin({settings:{[key]:0}}) }
			catch (error) {
				if (error.message.includes("settings." + key)) continue
				throw error
			}
			throw Error("accepted explicit zero for " + key)
		}
		export default defineAdmin({settings:{maxParallelism:0,preemptForCritical:false},
			queues:{ci:{weight:1,maxConcurrentRuns:0}},pools:{ci:{maxAgents:0}},retention:{keepLast:0}})
	`)
	cfg, err := orchestration.EvaluateAdmin(t.Context(), file)
	if err != nil || cfg.Settings == nil || cfg.Settings.PreemptForCritical == nil || *cfg.Settings.PreemptForCritical {
		t.Fatalf("settings: %+v, %v", cfg.Settings, err)
	}
}

func TestEvaluateAdminRejectsMalformedDefinitions(t *testing.T) {
	dir := t.TempDir()
	for _, source := range []string{
		`export default {}`, `export const config = defineAdmin({})`, `export default () => defineAdmin({})`,
		`export default Promise.resolve(defineAdmin({}))`, `Promise.reject("bad"); export default defineAdmin({})`,
		`export default defineAdmin({queues:[queue("ci",{weight:1}),queue("ci",{weight:2})]})`,
		`export default defineAdmin({pools:{a:{}, a:{maxAgents:1}}})`,
		`export default defineAdmin({queues:{ci:{weight:1, Weight:2}}})`,
		`export default defineAdmin({settings:{defaultQueue:pool("x")}})`,
		`export default defineAdmin({projects:{shop:{allowedPools:[queue("ci",{weight:1})]}}})`,
		`export default defineAdmin({projects:{shop:{allowedQueues:[,"ci"]}}})`,
		`export default defineAdmin({settings:{maxRuns:NaN}})`,
		`export default defineAdmin({settings:{preemptForCritical:null}})`,
		`export default defineAdmin({settings:{get maxReady(){return 1}}})`,
		`export default defineAdmin({settings:{toJSON(){return {}}}})`,
		`export default defineAdmin({settings:{defaultTimeout:undefined}})`,
		`export default defineAdmin({pools:{a:{description:"x".repeat(1 << 20)}}})`,
		`export default defineAdmin({pools:{a:{description:"界".repeat(400000)}}})`,
	} {
		file := adminFile(t, dir, "bad.ts", `import {defineAdmin,queue,pool} from "@nebula/sdk/admin"; `+source)
		if config, err := orchestration.EvaluateAdmin(t.Context(), file); err == nil {
			t.Errorf("accepted %s: %+v", source, config)
		}
	}
}

func TestEvaluateAdminDiagnosticsAndCancellation(t *testing.T) {
	dir := t.TempDir()
	file := adminFile(t, dir, "main.ts", `export {default} from "./bad.js"`)
	adminFile(t, dir, "bad.js", "import {defineAdmin} from '@nebula/sdk/admin'\nexport default defineAdmin({settings:{maxRun:1}})")
	_, err := orchestration.EvaluateAdmin(t.Context(), file)
	checkDiagnostic(t, err, "bad.js", 2, 16, "settings.maxRun")
	adminFile(t, dir, "bad.js", `import {defineAdmin} from "@nebula/sdk/admin"; for(;;){}; export default defineAdmin({})`)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := orchestration.EvaluateAdmin(ctx, file); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected interruption, got %v", err)
	}
}

func TestAdminUnavailableToPipelinesAndProjects(t *testing.T) {
	const declaration = `import {defineAdmin} from "@nebula/sdk/admin"; export default defineAdmin({})`
	if _, err := orchestration.Compile("entry.ts", declaration); err == nil {
		t.Error("admin SDK available in pipeline")
	}
	files := fstest.MapFS{
		"nebula.ts": {Data: []byte(`import {project} from "@nebula/sdk/project"
			import job from "./job.ts"
			export default project({name:"shop",pipelines:{job}})`)},
		"job.ts":          {Data: []byte(`import {pipeline} from "@nebula/sdk"; export default pipeline("job", () => 1)`)},
		"nebula.admin.ts": {Data: []byte(`throw Error("unexpected admin evaluation"); ` + declaration)},
	}
	snapshot, _, err := orchestration.CaptureProject(t.Context(), files)
	if err != nil || len(snapshot.Sources) != 2 {
		t.Fatalf("project captured unrelated admin declarations: %v, %v", snapshot.Sources, err)
	}
	files["nebula.ts"].Data = append([]byte(`import "./nebula.admin.ts"; `), files["nebula.ts"].Data...)
	if _, _, err := orchestration.CaptureProject(t.Context(), files); err == nil || !strings.Contains(err.Error(), "@nebula/sdk/admin") {
		t.Fatalf("project had access to admin SDK: %v", err)
	}
}
