package orchestration_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"nebula/internal/engine"
)

func TestTaskJSONBoundaries(t *testing.T) {
	p := compile(t, `
		import { pipeline, child, step, all } from "@nebula/sdk"
		import { sha256 } from "@nebula/sdk/steps"
		const echo = pipeline("echo", data => data)
		const prepare = pipeline("prepare", array => {
			const digest = sha256("abc")
			return array ? [digest] : {digest}
		})
		export default pipeline("main", async ([destination, array]) => {
			if (destination === "child result") return child(prepare, array)
			const data = await prepare(array)
			switch (destination) {
			case "child argument": return child(echo, data)
			case "step": return step("send")(data)
			case "root": return data
			case "joined": return all(data)
			}
		})
	`)
	var calls atomic.Int32
	steps := engine.Registry{
		"sha256": engine.Step(func(context.Context, string) (string, error) {
			calls.Add(1)
			return "hash", nil
		}),
		"send": engine.Step(func(context.Context, any) (int, error) {
			t.Error("nested handle reached the handler")
			return 0, nil
		}),
	}
	for _, destination := range []string{"root", "step", "child argument", "child result"} {
		for _, array := range []bool{false, true} {
			input, _ := json.Marshal([]any{destination, array})
			if out, err := p.Run(t.Context(), input, steps); err == nil || !strings.Contains(err.Error(), "Task as JSON; use await or all()") {
				t.Errorf("%s: got %s, %v", input, out, err)
			}
		}
	}
	if calls.Load() != 0 {
		t.Fatal("serialization demanded the nested step")
	}
	if out, err := p.Run(t.Context(), json.RawMessage(`["joined",false]`), steps); err != nil || string(out) != `{"digest":"hash"}` || calls.Load() != 1 {
		t.Fatalf("named join: %s, %v, %d calls", out, err, calls.Load())
	}
}

func TestChildJSONDefaultsAndNull(t *testing.T) {
	p := compile(t, `
		import { pipeline, child, input, all } from "@nebula/sdk"
		const name = pipeline("name", (text = "default") => text)
		const options = pipeline("options", p => p.tag, {inputs:{tag:input.string({default:"main"})}})
		const missing = pipeline("missing", () => undefined)
		const pair = pipeline("pair", (a, b) => [a,b])
		export default pipeline("main", async () => {
			try {
				await child(pair, undefined, "later")
				throw Error("accepted a missing argument")
			} catch (error) {
				if (!error.message.includes("only trailing child arguments")) throw error
			}
			if (await missing() !== undefined || await child(missing) !== null) throw Error("wrong result")
			return all([child(name), child(name, undefined), child(name, missing()),
				child(name, null), child(name, "value"), child(options, undefined)])
		})
	`)
	const want = `["default","default","default",null,"value","main"]`
	if out, err := p.Run(t.Context(), nil, nil); err != nil || string(out) != want {
		t.Fatalf("child results: %s, %v", out, err)
	}
}
