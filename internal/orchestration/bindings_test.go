package orchestration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"nebula/internal/binding"
	"nebula/internal/engine"
)

func TestFileBindingsBridge(t *testing.T) {
	p := compile(t, `
		import { pipeline, extension, step, secret, resource } from "@nebula/sdk"
		import { exec } from "@nebula/sdk/build"
		const files = {
			secretFiles: {NPM_CONFIG_USERCONFIG: secret("npm-config")},
			resourceFiles: {DESTINATION: resource("releases", "oci.registry/v1")}
		}
		const tag = step("ci.tag", files)
		const report = extension("ci.report", {
			...files, input: value => value.trim(), output: Number,
			concurrency: {group: tag => "release:" + tag, limit: 1}
		})
		export default pipeline("release", async () => {
			await exec("publish", {
				argv: ["npm", "publish"], env: {MODE: "test"}, ...files,
				outputs: ["out"], cache: {version: "1"}
			})
			return report(tag("api", 2))
		})
	`)
	want := []binding.Request{
		{Env: "DESTINATION", Name: "releases", Type: "oci.registry/v1"},
		{Env: "NPM_CONFIG_USERCONFIG", Name: "npm-config"},
	}
	handler := func(input, output string) engine.Handler {
		return engine.Step(func(ctx context.Context, data json.RawMessage) (string, error) {
			if string(data) != input {
				t.Errorf("handler input: %s, want %s", data, input)
			}
			if got := engine.Placement(ctx).Bindings; !slices.Equal(got, want) {
				t.Errorf("binding requests: %+v, want %+v", got, want)
			}
			return output, nil
		})
	}
	store := signalStore(t)
	run := engine.Run{
		ID: "release", History: store,
		Bindings: []binding.Capability{
			{Name: "npm-config", Digest: strings.Repeat("a", 64)},
			{Name: "releases", Type: "oci.registry/v1", Digest: strings.Repeat("b", 64)},
		},
		Steps: engine.Registry{
			"exec":      handler(`{"argv":["npm","publish"],"env":{"MODE":"test"},"outputs":["out"],"cache":{"version":"1"}}`, "tree"),
			"ci.tag":    handler(`["api",2]`, " v2 "),
			"ci.report": handler(`"v2"`, "42"),
		},
	}
	for range 2 {
		if out, err := p.Execute(t.Context(), nil, run); err != nil || string(out) != "42" {
			t.Fatalf("release: %s, %v", out, err)
		}
		run.Resume, run.Steps = true, nil
	}
	nodes := inspect(t, store, run.ID).Nodes
	if len(nodes) != 4 || nodes[3].Options == nil || !slices.Equal(nodes[3].Options.Bindings, want) ||
		nodes[3].Options.Concurrency.Group != "release:v2" {
		t.Fatalf("lost scheduling metadata: %+v", nodes)
	}
}

func TestFileBindingsValidationInVM(t *testing.T) {
	for _, invalid := range []struct{ expr, message string }{
		{`({data: token})`, "cannot be serialized"},
		{`step("ci.tag")(registry)`, "cannot be serialized"},
		{`String(token)`, "cannot be serialized"},
		{`exec("x", {argv:["x"], secretFiles:{TOKEN:{name:"token"}}})`, "secret()"},
		{`exec("x", {argv:["x"], resourceFiles:{Path:registry}})`, "Reserved"},
		{`exec("x", {argv:["x"], env:{TOKEN:"x"}, secretFiles:{TOKEN:token}})`, "Conflicting"},
		{`step("log", {secretFiles:{TOKEN:token}})("x")`, "namespaced"},
		{`workspace({}, ws => ws.exec("x", ["x"], {resourceFiles:{REGISTRY:registry}}))`, "workspace"},
	} {
		p := compile(t, `
			import { pipeline, step, secret, resource } from "@nebula/sdk"
			import { exec, workspace } from "@nebula/sdk/build"
			const token = secret("token")
			const registry = resource("releases", "oci.registry/v1")
			export default pipeline("invalid", () => `+invalid.expr+`)`)
		if _, err := p.Run(t.Context(), nil, nil); err == nil || !strings.Contains(err.Error(), invalid.message) {
			t.Errorf("%s: %v, expected %q", invalid.expr, err, invalid.message)
		}
	}
}
