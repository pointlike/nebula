package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/environment"
)

func TestEnvironmentDiscoveryAndGrants(t *testing.T) {
	dir := t.TempDir()
	write := func(name, contents string) string {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	defs := write("environments.ts", `
		import { environment } from "@nebula/sdk"
		export const tools = environment("tools", {image:"registry.example:5000/org/tools:1"})
		export const tests = environment("tests", {image:"alpine", network:"bridge"})`)
	pipeline := write("main.ts", `
		import { pipeline } from "@nebula/sdk"
		import { exec } from "@nebula/sdk/build"
		import { tools, tests } from "./environments.ts"
		export default pipeline("example", () =>
		  exec("probe", { environment: tests, argv: ["must-never-start"] }))`)
	var out bytes.Buffer
	invoke := func(args ...string) error {
		out.Reset()
		return run(t.Context(), args, &out, io.Discard)
	}
	t.Setenv("PATH", dir)
	for _, file := range []string{defs, pipeline} {
		if err := invoke("env", "list", file); err != nil {
			t.Fatal(err)
		}
		var specs []environment.Spec
		if err := json.Unmarshal(out.Bytes(), &specs); err != nil || len(specs) != 2 || specs[0].Name != "tests" ||
			specs[1].Name != "tools" || specs[1].Network != "none" || specs[0].Pin != nil {
			t.Fatalf("unexpected declarations: %s (%v)", out.String(), err)
		}
	}
	if err := invoke("env", "inspect", "tools", pipeline); err != nil || !strings.Contains(out.String(), "org/tools:1") {
		t.Fatalf("inspect: %s (%v)", out.String(), err)
	}
	if err := invoke("env", "check", "--allow-exec", "--environment", "tools=host", "--environment", "tests=host", defs); err != nil ||
		strings.Count(out.String(), `"executor": "host"`) != 2 {
		t.Fatalf("check: %s (%v)", out.String(), err)
	}
	for _, tc := range []struct {
		flags []string
		want  string
	}{
		{nil, "container execution is not enabled"},
		{[]string{"--allow-exec"}, "--container-runtime"},
		{[]string{"--container-runtime", "docker"}, "--allow-container-network"},
		{[]string{"--environment", "tests=host"}, "--allow-exec"},
		{[]string{"--container-runtime", "bad"}, "podman or docker"},
		{[]string{"--remote", "--container-runtime", "docker"}, "coordinator"},
	} {
		args := append([]string{"run", "--artifacts", dir}, tc.flags...)
		if err := invoke(append(args, pipeline)...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: expected %q, got %v", tc.flags, tc.want, err)
		}
	}
}

func TestHostOverridePinnedAndExplicit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires sh")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "build.ts")
	if err := os.WriteFile(file, []byte(`
		import { environment, pipeline } from "@nebula/sdk"
		import { exec } from "@nebula/sdk/build"
		const tool = environment("tool", { image: "example.invalid/compiler:1" })
		export default pipeline("build", () =>
		  exec("compile", { environment: tool, argv: ["sh", "-c", "echo on-host"] }))`), 0600); err != nil {
		t.Fatal(err)
	}
	var logs, out bytes.Buffer
	named := []string{"--db", filepath.Join(dir, "runs.db"), "--id", "example"}
	invoke := func(action string, flags ...string) error {
		logs.Reset()
		out.Reset()
		args := append([]string{action}, named...)
		return run(t.Context(), append(args, flags...), &out, &logs)
	}
	args := []string{"--allow-exec", "--artifacts", dir, "--environment", "tool=host", file}
	if err := invoke("run", args...); err != nil || !strings.Contains(logs.String(), "on-host") {
		t.Fatalf("host override: %s, %v", logs.String(), err)
	}
	if err := invoke("inspect"); err != nil {
		t.Fatal(err)
	}
	var trace engine.Trace
	if err := json.Unmarshal(out.Bytes(), &trace); err != nil || len(trace.Nodes) != 2 {
		t.Fatalf("inspect: %s, %v", out.String(), err)
	}
	spec := trace.Nodes[1].Options.Environment
	if spec.Image != "example.invalid/compiler:1" || spec.Pin.Executor != "host" || spec.Pin.Arch != runtime.GOARCH {
		t.Fatalf("unexpected host pin: %+v", spec)
	}
	if err := invoke("resume", "--allow-exec", "--artifacts", dir, file); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("resumed without matching override: %v", err)
	}
	if err := invoke("resume", args...); err != nil || logs.Len() != 0 {
		t.Fatalf("replayed process: %q, %v", logs.String(), err)
	}
}
