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
	write("helper.ts", `import {snapshot} from "@nebula/sdk/build"
export function helper(n: number) {
  if (n > 0) throw Error("body was executed")
  return snapshot(".")
}`)
	ds = checkJSON(t, true, entry)
	if len(ds) != 1 || ds[0].Code != "NB2002" || !strings.Contains(ds[0].Message, "--allow-read") {
		t.Fatal(ds)
	}
	unopened := filepath.Join(dir, "absent")
	objects := filepath.Join(dir, "objects")
	if ds := checkJSON(t, true, entry, "--input", `{"n":1}`, "--allow-read", unopened, "--artifacts", objects); len(ds) != 0 {
		t.Fatal(ds)
	}
	for _, path := range []string{unopened, objects} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("check touched %q", path)
		}
	}
	ds = checkJSON(t, false, entry, "--allow-read", unopened, "--artifacts", objects, "--input", `{"n":0}`)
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

func TestCheckFormats(t *testing.T) {
	t.Chdir(t.TempDir())
	const root = "src,100%"
	if err := os.MkdirAll(filepath.Join(root, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(root, "nested", "run.ts")
	write := func(body string) {
		t.Helper()
		source := `import {pipeline, child} from "@nebula/sdk"
import {log} from "@nebula/sdk/steps"
export default pipeline("demo", async () => {
  ` + body + `
})`
		if err := os.WriteFile(entry, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(ok bool, args ...string) string {
		t.Helper()
		var out, logs strings.Builder
		err := run(t.Context(), append([]string{"check", entry, "--module-root", root}, args...), &out, &logs)
		if (err == nil) != ok {
			t.Fatalf("check %v: %v, stdout %q, stderr %q", args, err, out.String(), logs.String())
		}
		return out.String()
	}
	write(`log("dropped")`)
	plain := check(true, "--format", "plain")
	if !strings.HasPrefix(plain, entry+":4:3: warning NB1001:") || strings.Count(plain, "\n") != 1 ||
		!strings.Contains(plain, "Hint: Use await") {
		t.Fatalf("plain: %q", plain)
	}
	gh := check(true, "--format=github")
	if !strings.HasPrefix(gh, "::warning file=src%2C100%25/nested/run.ts,line=4,col=3,title=NB1001::") ||
		strings.Count(gh, "\n") != 1 || !strings.Contains(gh, "Hint:") {
		t.Fatalf("github: %q", gh)
	}
	human := check(true)
	if !strings.Contains(human, "nested/run.ts:4:3  warning NB1001") ||
		!strings.Contains(human, "  4 │   log(\"dropped\")\n    │   ^") {
		t.Fatalf("human: %q", human)
	}
	if got, want := check(true, "--format", "json"), check(true, "--json"); got != want ||
		!strings.Contains(got, `"file":"nested/run.ts"`) || strings.Contains(got, "dropped") {
		t.Fatalf("json: got %q, want %q", got, want)
	}
	write(`await child(log("oops"))`)
	if got := check(false, "--format", "github"); !strings.HasPrefix(got, "::error ") || !strings.Contains(got, "title=NB1005::") {
		t.Fatalf("github error: %q", got)
	}
	write(`await log("joined")`)
	for _, format := range []string{"plain", "github"} {
		if got := check(true, "--format", format); got != "" {
			t.Fatalf("clean %s: %q", format, got)
		}
	}
	if got := check(true, "--json"); got != "[]\n" {
		t.Fatalf("clean JSON: %q", got)
	}
	check(false, "--format", "typo")
	check(false, "--json", "--format", "plain")
}

func TestCheckEscapesWorkflowCommands(t *testing.T) {
	var out strings.Builder
	d := lint.Diagnostic{
		File: "a%0A:,\r\nb.ts", Code: "NB2001", Severity: "error",
		Message: "100%: x,y\r\n::warning::injected", Hint: "a%0Ab\nc",
	}
	if err := writeAnnotation(&out, "github", d); err != nil {
		t.Fatal(err)
	}
	const want = "::error file=a%250A%3A%2C%0D%0Ab.ts,title=NB2001::100%25: x,y%0D%0A::warning::injected Hint: a%250Ab%0Ac\n"
	if out.String() != want {
		t.Fatalf("workflow command: %q", out.String())
	}
}

func TestCheckGrantLoadReports(t *testing.T) {
	t.Chdir(t.TempDir())
	const path = "missing,100%:grant"
	for _, flag := range []string{"--bindings", "--extension"} {
		ds := checkJSON(t, false, "entry.ts", flag, path)
		if len(ds) != 1 || ds[0].File != path || ds[0].Code != "NB2001" || ds[0].Severity != "error" ||
			ds[0].Line != 0 || !strings.Contains(ds[0].Message, strings.TrimPrefix(flag, "--")) {
			t.Fatalf("%s: %+v", flag, ds)
		}
	}
	for format, prefix := range map[string]string{
		"github": "::error file=missing%2C100%25%3Agrant,title=NB2001::",
		"plain":  path + ": error NB2001:",
		"human":  path + "  error NB2001:",
	} {
		var out, logs strings.Builder
		err := run(t.Context(), []string{"check", "--format", format, "--extension", path}, &out, &logs)
		if err == nil || !strings.HasPrefix(out.String(), prefix) || strings.Count(out.String(), "\n") != 1 {
			t.Fatalf("%s: %v, stdout %q, stderr %q", format, err, out.String(), logs.String())
		}
	}
	extensionFile(t, ".", "bindings.json", `{"secrets":{"key":{"value":"PRIVATE"}}}`)
	extensionFile(t, ".", "extension.json", `{"name":"test","version":"1","protocol":1,"handlers":{"test.echo":{"command":["./missing","PRIVATE"]}}}`)
	for flag, input := range map[string]string{"--bindings": "bindings.json", "--extension": "."} {
		var out, logs strings.Builder
		err := run(t.Context(), []string{"check", "--format=json", flag, input}, &out, &logs)
		var ds []lint.Diagnostic
		if err == nil || json.Unmarshal([]byte(out.String()), &ds) != nil || len(ds) != 1 || ds[0].Code != "NB2001" ||
			strings.Contains(out.String()+logs.String()+err.Error(), "PRIVATE") {
			t.Fatalf("%s: %v, stdout %q, stderr %q", flag, err, out.String(), logs.String())
		}
	}
}

func TestCheckLongExcerpt(t *testing.T) {
	var out strings.Builder
	const marker = "task.digest"
	line := strings.Repeat("😀", 150) + marker + strings.Repeat("x", 200)
	printExcerpt(&out, line, 12, 301)
	source, caret, ok := strings.Cut(out.String(), "\n")
	if !ok || !strings.Contains(source, marker) || !strings.HasSuffix(source, "…") ||
		strings.Contains(source, "�") || len(source) > 400 {
		t.Fatal(out.String())
	}
	// Each emoji is two UTF-16 units. The gutter and ellipsis each
	// occupy one unit, just as on a short source line.
	before, _, _ := strings.Cut(source, marker)
	pad, _, _ := strings.Cut(caret, "^")
	if len([]rune(before))+strings.Count(before, "😀") != len([]rune(pad)) || !strings.Contains(caret, "^") {
		t.Fatal(out.String())
	}
}

func TestCheckBuildGrants(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "run.ts")
	objects := filepath.Join(dir, "unopened")
	if err := os.WriteFile(entry, []byte(`import {environment, pipeline} from "@nebula/sdk"
import {exec} from "@nebula/sdk/build"
const tools = environment("tools", {image:"alpine", network:"bridge"})
export default pipeline("build", async () => {
  await exec("host", {argv:["test"]})
  await exec("container", {environment:tools, argv:["test"]})
})`), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(flags ...string) []lint.Diagnostic {
		t.Helper()
		return checkJSON(t, true, append([]string{entry, "--artifacts", objects}, flags...)...)
	}
	if ds := check("--allow-exec"); len(ds) != 1 || ds[0].Line != 6 || ds[0].Code != "NB2002" ||
		!strings.Contains(ds[0].Message, "--container-runtime") || !strings.Contains(ds[0].Message, "--allow-container-network") {
		t.Fatalf("missing container grant: %+v", ds)
	}
	if ds := check("--container-runtime", "docker"); len(ds) != 2 || ds[0].Line != 5 ||
		!strings.Contains(ds[0].Message, "--allow-exec") || !strings.Contains(ds[1].Message, "--allow-container-network") {
		t.Fatalf("missing host and bridge grants: %+v", ds)
	}
	if ds := check("--allow-exec", "--environment", "tools=host"); len(ds) != 0 {
		t.Fatalf("host override: %+v", ds)
	}
	if ds := check("--allow-exec", "--container-runtime", "podman", "--allow-container-network"); len(ds) != 0 {
		t.Fatalf("complete grants: %+v", ds)
	}
	if _, err := os.Stat(objects); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("check opened the artifact store")
	}
}

func TestCheckImportedExtensionGrants(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "node_modules", "@test", "helpers")
	if err := os.MkdirAll(filepath.Join(pkg, "dist"), 0700); err != nil {
		t.Fatal(err)
	}
	const declaration = `import {extension as declare} from "@nebula/sdk"; export const echo = declare("test.echo", {input: x => x, output: x => x})`
	extensionFile(t, dir, "local.ts", declaration)
	extensionFile(t, dir, "default.ts", strings.Replace(declaration, "export const echo =", "export default", 1))
	extensionFile(t, pkg, "package.json", `{"exports":{"./calls":{"nebula":"./dist/index.js"}}}`)
	extensionFile(t, filepath.Join(pkg, "dist"), "index.js", `export {echo as send} from "../impl.ts"`)
	extensionFile(t, pkg, "impl.ts", declaration)
	grant, _ := echoExtension(t)
	want := lint.Diagnostic{
		File: "job.ts", Line: 3, Column: 39, Code: "NB2002", Severity: "warning",
		Message: "Local execution of test.echo needs --extension DIR.",
	}
	for _, setup := range []string{
		declaration,
		`import {echo} from "./local.ts"`,
		`import echo from "./default.ts"`,
		`import {send as echo} from "@test/helpers/calls"`,
		`import * as helpers from "@test/helpers/calls"; const echo = helpers.send`,
	} {
		entry := extensionFile(t, dir, "job.ts", `import {pipeline} from "@nebula/sdk"
`+setup+`
export default pipeline("test", () => echo("abc"))`)
		ds := checkJSON(t, true, entry)
		if len(ds) != 1 || ds[0] != want {
			t.Fatalf("%s: %+v", setup, ds)
		}
		if ds := checkJSON(t, true, entry, "--extension", grant); len(ds) != 0 {
			t.Fatalf("granted %s: %+v", setup, ds)
		}
	}
}

func TestCheckResourceTypeHint(t *testing.T) {
	dir := t.TempDir()
	entry, config := filepath.Join(dir, "use.ts"), filepath.Join(dir, "bindings.json")
	if err := os.WriteFile(entry, []byte(`import {pipeline, resource} from "@nebula/sdk"
import {exec} from "@nebula/sdk/build"
export default pipeline("demo", () => exec("run", {
  argv: ["use"], resourceFiles: {DB: resource("db", "database/v2")},
}))`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(`{"resources":{"db":{"type":"database/v1","config":{"url":"PRIVATE"}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	ds := checkJSON(t, true, entry, "--bindings", config, "--allow-exec", "--artifacts", filepath.Join(dir, "objects"))
	if len(ds) != 1 || ds[0].Code != "NB2002" || ds[0].Line != 4 ||
		!strings.Contains(ds[0].Hint, "database/v2") || strings.Contains(ds[0].Message+ds[0].Hint, "PRIVATE") {
		t.Fatalf("wrong resource grant: %+v", ds)
	}
}
