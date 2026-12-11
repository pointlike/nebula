package project

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir, path, text string) {
	t.Helper()
	name := filepath.Join(dir, path)
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadAndWatchClosure(t *testing.T) {
	dir := t.TempDir()
	const data = `{"name":"web.app","pipelines":{"build":"./jobs/build.ts","test":"jobs/test.ts"}}`
	write(t, dir, manifest, data)
	write(t, dir, "jobs/build.ts", `export {default} from "../shared/build.js"`)
	write(t, dir, "shared/build.js", `import {pipeline} from "@nebula/sdk";export default pipeline("build", () => 1)`)
	write(t, dir, "jobs/test.ts", `throw Error("do not evaluate"); export default () => 1`)
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	build := p.Pipelines["build"]
	if p.Name != "web.app" || len(p.Pipelines) != 2 || build.Entry != "jobs/build.ts" ||
		len(build.Sources) != 2 || len(p.Pipelines["test"].Sources) != 1 || build.Digest == "" {
		t.Fatalf("unexpected project: %+v", p)
	}
	write(t, dir, "jobs/unrelated.ts", "unknown")
	if p.Changed(dir) {
		t.Fatal("unrelated file triggered a refresh")
	}
	wire, err := json.Marshal(p)
	if err != nil || strings.Contains(string(wire), dir) || strings.Contains(string(wire), "unrelated") {
		t.Fatalf("unexpected project on the wire: %s (%v)", wire, err)
	}
	var published Project
	if err := json.Unmarshal(wire, &published); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "shared/build.js", `export default () => 2`)
	if !p.Changed(dir) {
		t.Fatal("missed edit to transitive dependency")
	}
	if m, err := published.Pipelines["build"].Describe(t.Context()); err != nil || m.Name != "build" {
		t.Fatalf("portable definition changed: %+v, %v", m, err)
	}
	p, err = Load(dir)
	if err != nil || p.Changed(dir) || p.Pipelines["build"].Digest == build.Digest {
		t.Fatalf("failed to refresh: %+v, %v", p, err)
	}
	write(t, dir, manifest, data+"\n")
	if !p.Changed(dir) {
		t.Fatal("missed manifest edit")
	}
}

func TestInvalidProject(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "job.ts", `export default () => 1`)
	for _, invalid := range []string{
		`{}`, `[]`, `null`, `{"name":"a","pipelines":{}}`, `{"name":"a","pipelines":[]}`,
		`{"name":"-a","pipelines":{"build":"job.ts"}}`, `{"name":"a","pipelines":{"../build":"job.ts"}}`,
		`{"name":"a","name":"b","pipelines":{"build":"job.ts"}}`,
		`{"name":"a","pipelines":{"build":"job.ts","b\u0075ild":"job.ts"}}`,
		`{"name":"a","pipelines":{"build":"job.ts"},"extra":1}`,
		`{"name":"a","pipelines":{"build":"job.ts"}} true`,
		`{"name":"a","pipelines":{"build":null}}`,
	} {
		write(t, dir, manifest, invalid)
		if _, err := Load(dir); err == nil {
			t.Errorf("accepted %s", invalid)
		}
	}
	for _, entry := range []string{"", "../job.ts", "/job.ts", "x/../job.ts", `.\job.ts`, "job.ts/", "job.ts#tag", "bad.json", "node_modules/job.ts"} {
		body, _ := json.Marshal(map[string]any{"name": "a", "pipelines": map[string]string{"job": entry}})
		write(t, dir, manifest, string(body))
		if _, err := Load(dir); err == nil {
			t.Errorf("accepted entry %q", entry)
		}
	}
}

func TestRejectProjectSymlinks(t *testing.T) {
	for _, name := range []string{manifest, "src", "src/job.ts", "lib.js"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, manifest, `{"name":"app","pipelines":{"build":"src/job.ts"}}`)
			write(t, dir, "src/job.ts", `export {default} from "../lib.js"`)
			write(t, dir, "lib.js", `export default () => 1`)
			p, err := Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			original := filepath.Join(dir, name)
			if err := os.Rename(original, original+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Base(original)+".real", original); err != nil {
				t.Fatal(err)
			}
			if !p.Changed(dir) {
				t.Fatal("missed symlink swap")
			}
			if _, err := Load(dir); err == nil {
				t.Fatal("accepted symlink")
			}
		})
	}
}
