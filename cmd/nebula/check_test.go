package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/lint"
)

func checkJSON(t *testing.T, wantOK bool, args ...string) []lint.Diagnostic {
	t.Helper()
	var out, logs strings.Builder
	err := run(t.Context(), append([]string{"check", "--json"}, args...), &out, &logs)
	var ds []lint.Diagnostic
	if (err == nil) != wantOK || json.Unmarshal([]byte(out.String()), &ds) != nil || ds == nil {
		t.Fatalf("check %q: %v, stdout %q, stderr %q", args, err, out.String(), logs.String())
	}
	return ds
}

func TestCheckClosure(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "run.ts")
	write := func(name, src string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("run.ts", `import {input, pipeline} from "@nebula/sdk"
import {helper} from "./helper.ts"
export default pipeline("run", params => helper(params.n), {inputs: {n:input.number({min: 1})}})`)
	write("unrelated.ts", `import "node:fs"`)
	write("helper.ts", `import {log} from "@nebula/sdk/steps"
export function helper(n: number) {
  log("never executed")
  return Math.random() + n
}`)
	ds := checkJSON(t, false, entry)
	if len(ds) != 2 || ds[0].File != "helper.ts" || ds[0].Line != 3 || ds[0].Column != 3 ||
		ds[0].Code != "NB1001" || ds[1].Line != 4 || ds[1].Severity != "error" {
		t.Fatal(ds)
	}
	write("helper.ts", `import {readText} from "@nebula/sdk/steps"
export function helper(n: number) {
  if (n > 0) throw Error("body was executed")
  return readText()
}`)
	ds = checkJSON(t, true, entry)
	if len(ds) != 1 || ds[0].Code != "NB2002" || !strings.Contains(ds[0].Message, "--file") {
		t.Fatal(ds)
	}
	unopened := filepath.Join(dir, "absent")
	if ds := checkJSON(t, true, entry, "--input", `{"n":1}`, "--file", unopened, "--artifacts", unopened, "--allow-exec"); len(ds) != 0 {
		t.Fatal(ds)
	}
	if _, err := os.Stat(unopened); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("check touched the granted path")
	}
	ds = checkJSON(t, false, entry, "--file", unopened, "--input", `{"n":0}`)
	if len(ds) != 1 || !strings.Contains(ds[0].Message, "at least 1") {
		t.Fatal(ds)
	}
	if ds := checkJSON(t, false, entry, "--input="); len(ds) != 1 || !strings.Contains(ds[0].Message, "--input") {
		t.Fatal(ds)
	}
	for _, invalid := range []string{`import "node:fs"`, `const v = `, `import("./"+name+".ts")`, `require("fs")`, `Date.now()`} {
		write("helper.ts", "export const helper = () => 1\n"+invalid)
		ds := checkJSON(t, false, entry)
		if len(ds) != 1 || ds[0].File != "helper.ts" || ds[0].Line != 2 || ds[0].Column < 1 {
			t.Fatalf("missing source location for %q: %+v", invalid, ds)
		}
	}
}

func TestCheckProjectTriggers(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "build.ts"), []byte(`
		import { input, pipeline } from "@nebula/sdk"
		export default pipeline("build", () => { throw Error("executed") }, {
			inputs: {revision: input.string()}
		})
	`), 0600); err != nil {
		t.Fatal(err)
	}
	setTrigger := func(trigger string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "nebula.ts"), []byte(`
			import { project, schedule, webhook, onSuccess } from "@nebula/sdk/project"
			import build from "./build.ts"
			export default project({name:"app",pipelines:{build},triggers:{release:`+trigger+`}})
		`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, rule := range []string{
		`schedule("not cron",build,{input:{revision:"v1"}})`,
		`schedule("0 2 * * *",build,{input:{revision:1}})`,
		`onSuccess(build, build, {input:{revision:"v1"}})`,
	} {
		setTrigger(rule)
		if ds := checkJSON(t, false, dir); len(ds) == 0 {
			t.Fatalf("expected diagnostics for %s", rule)
		}
	}
	setTrigger(`webhook(build,{secretEnv:"KEY",when:e=>!!e.body.active,input:e=>({revision:e.body.version})})`)
	check := func(ok bool, event string) []lint.Diagnostic {
		t.Helper()
		return checkJSON(t, ok, dir, "--trigger", "release", "--event", event)
	}
	if ds := check(true, `{"body":{"active":true,"version":"v1"}}`); len(ds) != 0 {
		t.Fatal(ds)
	}
	if ds := check(false, `{"body":{"active":true,"version":2}}`); len(ds) != 1 || !strings.Contains(ds[0].Message, "revision") {
		t.Fatal(ds)
	}
	if ds := check(true, `{"body":{"active":false}}`); len(ds) != 1 || !strings.Contains(ds[0].Message, "filtered") {
		t.Fatal(ds)
	}
}
