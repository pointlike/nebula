package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
)

func TestCatchAttemptTimeout(t *testing.T) {
	p := compile(t, `
		import { pipeline, step, extension, isStepError } from "@nebula/sdk"
		import { exec, workspace } from "@nebula/sdk/build"
		const limits = { timeout:"10ms", retry:{attempts:3} }
		const slow = step("slow", limits)
		const deploy = extension("test.deploy", {...limits, input:x=>x, output:x=>x})
		async function caught(task) {
			try { await task } catch (e) {
				if (!isStepError(e) || e.kind !== "timeout" || e.attempt !== 1) throw e
				return String(e)
			}
		}
		export default pipeline("demo", async () => [
			await caught(slow()),
			await caught(deploy(1)),
			await caught(exec("build", {...limits, argv:["make"]})),
			await workspace({}, ws => caught(ws.exec("edit", ["make"], {timeout:"10ms"})))
		])
	`)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		wait := func(ctx context.Context, raw json.RawMessage) (engine.Result, error) {
			if strings.Contains(string(raw), "timeout") {
				t.Errorf("scheduling leaked into input: %s", raw)
			}
			<-ctx.Done()
			return engine.Result{}, errors.New("handler stopped")
		}
		run := engine.Run{
			Steps: engine.Registry{"slow": wait, "test.deploy": wait, "exec": wait},
			Scopes: map[string]func() *engine.Scope{"workspace": func() *engine.Scope {
				return &engine.Scope{Steps: engine.Registry{"workspace.exec": wait}, Close: func() error { return nil }}
			}},
		}
		start := time.Now()
		out, err := p.Execute(ctx, nil, run)
		if err != nil || strings.Count(string(out), "step timeout") != 4 || time.Since(start) != 40*time.Millisecond {
			t.Fatalf("out=%s err=%v elapsed=%s", out, err, time.Since(start))
		}
	})
}
