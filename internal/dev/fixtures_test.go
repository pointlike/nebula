package dev

import (
	"testing"

	"nebula/internal/engine"
	"nebula/internal/orchestration"
)

func TestStrictFixtures(t *testing.T) {
	for _, file := range []string{`null`, `{} {}`, `{"steps":{"x":[]}}`, `{"steps":{"x":{"timeout":true}}}`, `{"steps":{"x":{"error":""}}}`, `{"steps":{"x":{"output":null,"error":"x"}}}`, `{"steps":{"x":{"missing":true},"x":{"output":1}}}`, `{"signals":{"x":{"timeout":false}}}`, `{"steps":{"x":{"Output":1}}}`, `{"children":{"":{"error":"oops"}}}`, `{"steps":null}`, `{"inpt":true}`} {
		if _, err := ParseFixtures([]byte(file)); err == nil {
			t.Errorf("accepted %s", file)
		}
	}
	f, err := ParseFixtures([]byte(`{"steps":{"exec":{"output":0},"compile":[{"output":null}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		c := map[key]int{}
		v := engine.Invocation{Kind: "step", Handler: "exec", Name: "compile"}
		if r, ok := f.next(v, c); !ok || string(r.Output) != "null" {
			t.Fatal(r)
		}
		if r, ok := f.next(v, c); !ok || !r.Missing {
			t.Fatalf("exhausted sequence fell through: %v", r)
		}
	}
}

func TestDevExecRetryFixture(t *testing.T) {
	p, err := orchestration.Compile("job.ts", `
		import { pipeline } from "@nebula/sdk"
		import { exec } from "@nebula/sdk/build"
		export default pipeline("job", () => exec("build", {
			argv:["make"], retry:{attempts:2, delay:1000, jitter:true, when:{exitCodes:[75]}}
		}))`)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"steps":{"x":{"exitCode":1}}}`, `{"steps":{"x":{"error":"busy","exitCode":0}}}`,
		`{"children":{"x":{"error":"bad","exitCode":75}}}`,
	} {
		if _, err := ParseFixtures([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	f, err := ParseFixtures([]byte(`{"steps":{"build":[{"error":"busy","exitCode":75},{"output":null}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	report, err := Run(t.Context(), p, Options{Fixtures: f, Auto: true})
	if err != nil || report.Status != "passed" || report.NowMs < 500 || report.NowMs > 1000 || report.Calls[0].Attempts != 2 {
		t.Fatalf("dev retry: %+v, %v", report, err)
	}
}

func TestLateInteractiveReply(t *testing.T) {
	p, err := orchestration.Compile("job.ts", `
		import { pipeline, step } from "@nebula/sdk"
		const slow = step("slow", {timeout: 100, retry:{attempts:3}})
		export default pipeline("job", async () => {
			try { await slow(); return false } catch { return true }
		})`)
	if err != nil {
		t.Fatal(err)
	}
	report, err := Run(t.Context(), p, Options{Auto: true, Overrides: map[engine.ID][]Reply{
		2: {{AtMs: 200, Output: []byte("null")}},
	}})
	if err != nil || string(report.Output) != "true" || report.NowMs != 100 || report.Calls[0].Attempts != 1 {
		t.Fatalf("dev timeout: %+v, %v", report, err)
	}
}
