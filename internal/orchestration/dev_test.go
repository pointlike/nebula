package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/orchestration"
)

func devProgram(t *testing.T, source string) *orchestration.Program {
	t.Helper()
	name := filepath.Join(t.TempDir(), "main.ts")
	if err := os.WriteFile(name, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := orchestration.CompileDev(name, "")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func devStart(t *testing.T, p *orchestration.Program, input json.RawMessage, depth int) *orchestration.DevVM {
	t.Helper()
	vm, err := p.DevVM(t.Context(), "test", input, depth)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vm.Close)
	return vm
}

func devAdvance(t *testing.T, vm *orchestration.DevVM, results ...engine.Result) engine.Turn {
	t.Helper()
	turn, err := vm.Advance(results)
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

func checkSite(t *testing.T, vm *orchestration.DevVM, id engine.ID, file string, line, col int, text string) {
	t.Helper()
	d := vm.Location(id)
	if d == nil || d.File != file || d.Line != line || d.Column != col || d.LineText != text {
		t.Fatalf("invocation %d: want %s:%d:%d %q, got %#v", id, file, line, col, text, d)
	}
}

func TestDevSourcesAndDirectAwait(t *testing.T) {
	const entry = `import { input, pipeline } from "@nebula/sdk"
import { inspect } from "../lib/helper.ts"
export default pipeline("main", args => inspect(args.text), {
  inputs: {text: input.string({default: "hello"})}
})`
	const helper = `import { read, notify } from "tools"
export async function inspect(text: string) {
  const marker = "😃"; await read(text)
  return notify(marker)
}`
	const pkg = `import { step } from "@nebula/sdk"
export const read = step("test.read")
export function notify(value) {
  return read(value)
}`
	root := t.TempDir()
	sources := map[string]string{
		"jobs/main.ts": entry, "lib/helper.ts": strings.ReplaceAll(helper, "\n", "\r\n"),
		"node_modules/tools/lib.js": pkg,
	}
	files := maps.Clone(sources)
	files["node_modules/tools/package.json"] = `{"name":"tools","exports":{"nebula":"./lib.js"}}`
	files["unrelated.ts"] = `throw Error("unrelated")`
	for name, text := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(root, "jobs/main.ts")
	before, err := orchestration.Capture(path, root)
	if err != nil {
		t.Fatal(err)
	}
	p, err := orchestration.CompileDev(path, root)
	if err != nil {
		t.Fatal(err)
	}
	after, err := orchestration.Capture(path, root)
	if err != nil || after.Digest != before.Digest {
		t.Fatalf("production digest changed: %q -> %q, %v", before.Digest, after.Digest, err)
	}
	captured := p.DevSources()
	if !maps.Equal(captured, sources) {
		t.Fatalf("unexpected source closure: %v", captured)
	}
	delete(captured, "lib/helper.ts")
	if err := os.Remove(filepath.Join(root, "lib/helper.ts")); err != nil {
		t.Fatal(err)
	}
	vm := devStart(t, p, nil, 0)
	turn := devAdvance(t, vm)
	if string(vm.Input()) != "{}" || len(turn.Commands) != 1 || string(turn.Commands[0].Input) != `"hello"` {
		t.Fatalf("input %s, turn %+v", vm.Input(), turn)
	}
	id := turn.Commands[0].ID
	checkSite(t, vm, id, "lib/helper.ts", 3, 30, `  const marker = "😃"; await read(text)`)
	turn = devAdvance(t, vm, engine.Result{Invocation: id, Output: json.RawMessage("null")})
	if len(turn.Commands) != 1 {
		t.Fatalf("package request: %+v", turn)
	}
	id = turn.Commands[0].ID
	checkSite(t, vm, id, "node_modules/tools/lib.js", 4, 10, "  return read(value)")
	turn = devAdvance(t, vm, engine.Result{Invocation: id, Output: json.RawMessage("42")})
	if string(turn.Output) != "42" {
		t.Fatalf("output: %s", turn.Output)
	}
}

func TestDevLazySites(t *testing.T) {
	p := devProgram(t, `import { all, pipeline, step } from "@nebula/sdk"
const work = step("work")
const early = work(0)
export default pipeline("main", () => {
  work("unused")
  const shared = work(1)
  const later = work(shared)
  return all([work(2), later, shared, early, shared])
})`)
	vm := devStart(t, p, nil, 0)
	turn := devAdvance(t, vm)
	if string(vm.Input()) != "null" || len(turn.Invocations) != 6 || len(turn.Commands) != 3 || vm.Location(7) != nil {
		t.Fatalf("unexpected input %s or turn %+v", vm.Input(), turn)
	}
	// The requests are not issued in creation order. The dependent call
	// already has an ID, though it can't be dispatched until the next turn.
	const join = `  return all([work(2), later, shared, early, shared])`
	checkSite(t, vm, 2, "main.ts", 8, 15, join)
	checkSite(t, vm, 3, "main.ts", 6, 18, `  const shared = work(1)`)
	checkSite(t, vm, 4, "main.ts", 7, 17, `  const later = work(shared)`)
	checkSite(t, vm, 5, "main.ts", 3, 15, `const early = work(0)`)
	checkSite(t, vm, 6, "main.ts", 8, 10, join)
	turn = devAdvance(t, vm, engine.Result{Invocation: 3, Output: json.RawMessage("11")})
	if len(turn.Commands) != 1 || turn.Commands[0].ID != 4 || string(turn.Commands[0].Input) != "11" {
		t.Fatalf("dependent request: %+v", turn)
	}
	turn = devAdvance(t, vm,
		engine.Result{Invocation: 4, Output: json.RawMessage("12")},
		engine.Result{Invocation: 5, Output: json.RawMessage("0")},
		engine.Result{Invocation: 2, Output: json.RawMessage("2")})
	if string(turn.Output) != "[2,12,11,0,11]" {
		t.Fatalf("shared result: %s", turn.Output)
	}
}

func TestDevWaitsAndChild(t *testing.T) {
	p := devProgram(t, `import { child, pipeline, sleep } from "@nebula/sdk"
import { run, signal } from "@nebula/sdk/events"
const ready = signal("ready", x => x)
const sub = pipeline("sub", async () => {
  await sleep(15)
  return ready({key: run.id, timeout: "1s"})
})
export default pipeline("main", () => child(sub))`)
	root := devStart(t, p, json.RawMessage("  123.0 "), 0)
	turn := devAdvance(t, root)
	if string(root.Input()) != "  123.0 " || len(turn.Commands) != 1 || len(turn.Invocations) != 2 || turn.Invocations[1].Kind != "child" {
		t.Fatalf("child request: %+v", turn)
	}
	cmd := turn.Commands[0]
	sub := devStart(t, p, cmd.Input, 1)
	turn = devAdvance(t, sub)
	if len(turn.Commands) != 1 || string(turn.Commands[0].Input) != "15" {
		t.Fatalf("timer request: %+v", turn)
	}
	id := turn.Commands[0].ID
	checkSite(t, sub, id, "main.ts", 5, 9, "  await sleep(15)")
	checkSite(t, root, cmd.ID, "main.ts", 8, 39, `export default pipeline("main", () => child(sub))`)
	turn = devAdvance(t, sub, engine.Result{Invocation: id, Output: json.RawMessage("null")})
	if len(turn.Commands) != 1 || string(turn.Commands[0].Input) != `{"key":"test","timeoutMs":1000}` {
		t.Fatalf("signal request: %+v", turn)
	}
	id = turn.Commands[0].ID
	checkSite(t, sub, id, "main.ts", 6, 10, `  return ready({key: run.id, timeout: "1s"})`)
	reply := json.RawMessage(`{"status":"received","data":42}`)
	turn = devAdvance(t, sub, engine.Result{Invocation: id, Output: reply})
	turn = devAdvance(t, root, engine.Result{Invocation: cmd.ID, Output: turn.Output})
	if string(turn.Output) != string(reply) {
		t.Fatalf("child result: %s", turn.Output)
	}
}

func TestDevErrorsAndCancellation(t *testing.T) {
	p := devProgram(t, `throw new Error("init")
export default () => 1`)
	_, err := p.DevVM(t.Context(), "", nil, 0)
	checkDiagnostic(t, err, "main.ts", 1, 7, "init")

	p = devProgram(t, `import { step } from "@nebula/sdk"
const check = step("check")
export default async () => {
  try { await check() } catch (e) {
    throw new Error("caught " + e.message)
  }
  for (;;) {}
}`)
	vm := devStart(t, p, nil, 0)
	turn := devAdvance(t, vm)
	_, err = vm.Advance([]engine.Result{{Invocation: turn.Commands[0].ID, Error: "rejected"}})
	checkDiagnostic(t, err, "main.ts", 5, 11, "caught check: rejected")
	var d *orchestration.DiagnosticError
	if !errors.As(err, &d) || d.LineText != `    throw new Error("caught " + e.message)` {
		t.Fatalf("missing source excerpt: %#v", d)
	}
	vm.Close()
	if _, err := vm.Advance(nil); err == nil {
		t.Fatal("advanced closed VM")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	vm, err = p.DevVM(ctx, "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	turn = devAdvance(t, vm)
	_, err = vm.Advance([]engine.Result{{Invocation: turn.Commands[0].ID, Output: json.RawMessage("null")}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("running VM ignored deadline: %v", err)
	}
	if _, err := p.DevVM(ctx, "", nil, 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("new VM ignored deadline: %v", err)
	}
}
