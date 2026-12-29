package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/dev"
	"nebula/internal/engine"
)

func devWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func devJSON(t *testing.T, status string, args ...string) dev.Report {
	t.Helper()
	var out, logs bytes.Buffer
	err := run(t.Context(), append([]string{"dev", "--json"}, args...), &out, &logs)
	var report dev.Report
	if json.Unmarshal(out.Bytes(), &report) != nil || report.Status != status || (err == nil) != (status == "passed") {
		t.Fatalf("dev %q: %v, %s, %s", args, err, out.String(), logs.String())
	}
	return report
}

func TestDevJSONLoadErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	devWrite(t, "entry.ts", `import {pipeline} from "@nebula/sdk"; export default pipeline("demo", () => 1)`)
	devWrite(t, "broken.db", "PRIVATE")
	devWrite(t, "bad.json", `{"steps":{"echo":{"output":"PRIVATE","error":"PRIVATE"}}}`)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--from", "run", "--db", "missing.db"}, "history"},
		{[]string{"--from", "run", "--db", "broken.db"}, "history"},
		{[]string{"--fixtures", "missing.json"}, "missing.json"},
		{[]string{"--fixtures", "bad.json"}, "bad.json"},
	} {
		var out, logs bytes.Buffer
		err := run(t.Context(), append([]string{"dev", "--json", "entry.ts"}, tc.args...), &out, &logs)
		var report struct {
			dev.Report
			Error string `json:"error"`
		}
		if err == nil || json.Unmarshal(out.Bytes(), &report) != nil || report.Status != "failed" ||
			report.Calls == nil || len(report.Calls) != 0 || !strings.Contains(report.Error, tc.want) ||
			strings.Contains(out.String()+logs.String()+err.Error(), "PRIVATE") {
			t.Fatalf("dev %v: %v, stdout %q, stderr %q", tc.args, err, out.String(), logs.String())
		}
	}
}

func TestDevReplayForkAndExport(t *testing.T) {
	dir := t.TempDir()
	entry, db := filepath.Join(dir, "entry.ts"), filepath.Join(dir, "runs.db")
	source := filepath.Join(dir, "input")
	devWrite(t, source, "private payload")
	const original = `import {pipeline} from "@nebula/sdk"
import {readText,log} from "@nebula/sdk/steps"
export default pipeline("example",async()=>{
  const text=await readText()
  await log("ok")
  return text
})`
	devWrite(t, entry, original)
	args := []string{"run", entry, "--id", "snapshot", "--db", db, "--file", source}
	if err := run(t.Context(), args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	replay := []string{entry, "--from", "snapshot", "--db", db}
	devWrite(t, entry, strings.Replace(original, "return text", "return text.toUpperCase()", 1))
	r := devJSON(t, "passed", replay...)
	if r.Change != "" || r.OutputMatch == nil || *r.OutputMatch || r.Output != nil || len(r.Calls) != 2 || r.Calls[0].Output != nil || r.Calls[0].Source != "recorded" || r.Calls[0].Line != 4 {
		t.Fatalf("%+v", r)
	}
	r = devJSON(t, "passed", append(replay, "--show-values")...)
	if string(r.Output) != `"PRIVATE PAYLOAD"` || string(r.Calls[0].Output) != `"private payload"` {
		t.Fatal("missing explicit previews")
	}
	// Changing just the step arguments must stop reuse even when invocation
	// names, dependency edges and IDs are identical.
	devWrite(t, entry, strings.Replace(original, `log("ok")`, `log(text)`, 1))
	r = devJSON(t, "passed", replay...)
	if r.ChangedID != 3 || !strings.Contains(r.Change, "input") || r.Calls[0].Source != "recorded" || r.Calls[1].Source != "builtin" {
		t.Fatalf("%+v", r)
	}
	devWrite(t, entry, strings.Replace(original, "return text", "throw Error(text)", 1))
	var out bytes.Buffer
	if err := run(t.Context(), append([]string{"dev", "--json"}, replay...), &out, io.Discard); err == nil || strings.Contains(out.String()+err.Error(), "private payload") {
		t.Fatalf("private error: %v / %s", err, out.String())
	}
	file := filepath.Join(dir, "case.json")
	export := []string{"dev", "--from", "snapshot", "--db", db, "--export-fixtures", file}
	if err := run(t.Context(), export, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), export, io.Discard, io.Discard); !errors.Is(err, os.ErrExist) {
		t.Fatalf("overwrite: %v", err)
	}
	data, err := os.ReadFile(file)
	if err != nil || bytes.Contains(data, []byte("private")) || !bytes.Contains(data, []byte(`"missing": true`)) {
		t.Fatalf("export: %s (%v)", data, err)
	}
	devWrite(t, entry, original)
	devJSON(t, "waiting", entry, "--fixtures", file)
	devWrite(t, file, strings.Replace(string(data), `"missing": true`, `"output": "fake"`, 1))
	if r := devJSON(t, "passed", entry, "--fixtures", file); string(r.Output) != `"fake"` {
		t.Fatal(r)
	}
	after, err := os.ReadFile(db)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("database changed: %v", err)
	}
	devWrite(t, entry, strings.Replace(original, "ok", "changed", 1))
	args[0] = "resume"
	if err := run(t.Context(), args, io.Discard, io.Discard); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("resume: %v", err)
	}
}

func TestDevForkInvalidatesPendingSibling(t *testing.T) {
	dir := t.TempDir()
	path, db := filepath.Join(dir, "main.ts"), filepath.Join(dir, "r.db")
	const program = `import {pipeline,all} from "@nebula/sdk"
import {lineCount,sha256} from "@nebula/sdk/steps"
export default pipeline("two",()=>all([lineCount("abc"),sha256("abc")]))`
	devWrite(t, path, program)
	if err := run(t.Context(), []string{"run", path, "--id", "parallel", "--db", db}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	devWrite(t, path, strings.Replace(program, `sha256("abc")`, `sha256("xyz")`, 1))
	r := devJSON(t, "passed", path, "--from", "parallel", "--db", db)
	if len(r.Calls) != 2 || r.ChangedID != 3 || r.Calls[0].Source != "builtin" || r.Calls[1].Source != "builtin" {
		t.Fatal(r)
	}
}

func TestDevInteractiveTimeRetriesAndSignals(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.ts")
	devWrite(t, path, `import {pipeline,step,sleep} from "@nebula/sdk"
import {signal} from "@nebula/sdk/events"
const migrate=step("db.migrate",{retry:{attempts:2,delay:"2s"}})
const ack=signal("approved",x=>x)
export default pipeline("release",async()=>{
  const version=await migrate()
  const review=await ack({key:"v",timeout:"1m"})
  if(review.status==="timeout")return "expired"
  await sleep("100ms")
  return [version,review.data]
})`)
	var out bytes.Buffer
	commands := `fail 2 lost connection
advance 2s
mock 2 17
advance 1s
signal 3 "yes"
advance 100ms
reset
mock 2 21
advance 1m
quit
`
	if err := devCommand(t.Context(), []string{path}, strings.NewReader(commands), &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"retrying", "2 attempts", "passed · 3100ms virtual", `[17,"yes"]`, `"expired"`} {
		if !strings.Contains(out.String(), part) {
			t.Fatalf("missing %q:\n%s", part, out.String())
		}
	}
	file := filepath.Join(dir, "mock.json")
	devWrite(t, file, `{"steps":{"db.migrate":[{"error":"transient"},{"output":12}]},"signals":{"approved":{"timeout":true}}}`)
	r := devJSON(t, "passed", path, "--fixtures", file)
	if string(r.Output) != `"expired"` || r.NowMs != 62000 || r.Calls[0].Attempts != 2 {
		t.Fatal(r)
	}
}

func TestDevNeverExecutes(t *testing.T) {
	dir := t.TempDir()
	path, marker := filepath.Join(dir, "main.ts"), filepath.Join(dir, "write")
	devWrite(t, path, `import {pipeline,secret} from "@nebula/sdk"
import {exec} from "@nebula/sdk/build"
export default pipeline("run",()=>exec("deploy",{argv:["touch","`+marker+`"],secretFiles:{TOKEN:secret("registry")}}))`)
	r := devJSON(t, "waiting", path)
	if len(r.Calls) != 1 || r.Calls[0].Name != "deploy" || r.Calls[0].Handler != "exec" || r.Calls[0].Status != "missing" {
		t.Fatal(r)
	}
	for _, flag := range []string{"--allow-exec", "--bindings", "--extension", "--source"} {
		if err := run(t.Context(), []string{"dev", path, "--once", flag, dir}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "flag provided but not defined") {
			t.Fatal(err)
		}
	}
	file := filepath.Join(dir, "mock.json")
	devWrite(t, file, `{"steps":{"exec":{"error":"unexpected fallback"},"deploy":{"output":null}}}`)
	devJSON(t, "passed", path, "--fixtures", file)
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("effect: %v", err)
	}
}

func TestDevClockRespectsImmediateTimeoutAfterSleep(t *testing.T) {
	entry := filepath.Join(t.TempDir(), "timer.ts")
	devWrite(t, entry, `import {pipeline, sleep} from "@nebula/sdk"
import {signal} from "@nebula/sdk/events"
const done=signal("done",x=>x)
export default pipeline("timer",async()=>{
  await sleep("5m")
  return await done({key:"now",timeout:0})
})`)
	r := devJSON(t, "passed", entry)
	if r.NowMs != 300000 || string(r.Output) != `{"status":"timeout"}` {
		t.Fatal(r)
	}
}

func TestDevSuspendedRecordingStaysReadOnly(t *testing.T) {
	dir := t.TempDir()
	path, db := filepath.Join(dir, "main.ts"), filepath.Join(dir, "runs.db")
	devWrite(t, path, `import {pipeline} from "@nebula/sdk"
import {signal} from "@nebula/sdk/events"
const go = signal("release", x => x)
export default pipeline("job",async input => {
  const request = await go({key:input.key,timeout:"1h"})
  return request.status==="received" ? request.data : "expired"
})`)
	args := []string{"run", path, "--db", db, "--id", "x", "--input", `{"key":"prod"}`}
	var out bytes.Buffer
	exec := func(command ...string) string {
		t.Helper()
		out.Reset()
		if err := run(t.Context(), command, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out.String())
	}
	if !strings.Contains(exec(args...), `"waiting"`) {
		t.Fatal("expected suspended signal")
	}
	fixture := filepath.Join(dir, "scenario.json")
	devWrite(t, fixture, `{"signals":{"release":{"output":"mock"}}}`)
	r := devJSON(t, "passed", path, "--from", "x", "--db", db, "--fixtures", fixture, "--show-values")
	if string(r.Output) != `"mock"` || r.RecordedStatus != "waiting" {
		t.Fatal(r)
	}
	args[0] = "resume"
	if !strings.Contains(exec(args...), `"waiting"`) {
		t.Fatal("simulated signal woke real run")
	}
	exec("signal", "--db", db, "--id", "real", "--key", "prod", "--data", `"real"`, "x", "release")
	if got := exec(args...); got != `"real"` {
		t.Fatal(got)
	}
	// Completion consumes the wakeup. The private start snapshot still
	// supplies the original input, without opting into public previews.
	r = devJSON(t, "passed", path, "--from", "x", "--db", db)
	if len(r.Calls) != 1 || r.Calls[0].Source != "recorded" || r.OutputMatch == nil || !*r.OutputMatch || r.Output != nil || r.Calls[0].Output != nil {
		t.Fatal("completed replay lost its input or exposed private values")
	}
	r = devJSON(t, "passed", path, "--from", "x", "--db", db, "--input", args[len(args)-1])
	if len(r.Calls) != 1 || r.Calls[0].Source != "recorded" || r.OutputMatch == nil || !*r.OutputMatch {
		t.Fatal(r)
	}
}
