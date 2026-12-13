package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/artifact"
	"nebula/internal/catalog"
	"nebula/internal/project"
)

func TestInitStarters(t *testing.T) {
	for _, tt := range []struct {
		kind, dir string
		args      []string
	}{
		{"minimal", ".", nil},
		{"automation", "my reminders", []string{"--template", "automation", "my reminders"}},
		{"build", "examples/hello", []string{"examples/hello", "--template=build"}},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			t.Chdir(t.TempDir())
			var out, logs bytes.Buffer
			invoke := func(args ...string) string {
				t.Helper()
				out.Reset()
				logs.Reset()
				if err := run(t.Context(), args, &out, &logs); err != nil {
					t.Fatalf("%v: %v\n%s%s", args, err, &out, &logs)
				}
				return out.String()
			}
			next := invoke(append([]string{"init"}, tt.args...)...)
			t.Chdir(tt.dir)
			if !strings.Contains(next, "nebula describe") || !strings.Contains(next, "nebula dev build.ts --fixtures fixtures.json --once") {
				t.Fatalf("missing preview instructions: %s", next)
			}
			invoke("dev", "build.ts", "--fixtures", "fixtures.json", "--once")
			if err := initProject(nil, io.Discard, io.Discard); err == nil {
				t.Fatal("reinitialized an existing project")
			}
			p, err := project.Load(".")
			if err != nil {
				t.Fatal(err)
			}
			if p.Pipelines["build"].Entry != "build.ts" {
				t.Fatal("missing build pipeline")
			}
			if _, err := catalog.PreparePublication(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			invoke("check")
			switch tt.kind {
			case "minimal":
				t.Setenv("PATH", t.TempDir())
				want := fmt.Sprintf(`{"lines":1,"digest":"%x"}`, sha256.Sum256([]byte("Hello, Nebula!")))
				if got := invoke("run", "build.ts"); strings.TrimSpace(got) != want || !strings.Contains(next, "nebula run build.ts") {
					t.Fatalf("default run: %s\n%s", got, next)
				}
			case "automation":
				triggers, err := p.Triggers(t.Context())
				if err != nil || len(triggers) != 2 {
					t.Fatalf("triggers: %+v, %v", triggers, err)
				}
				invoke("check", "--trigger", "weekdays", "--event", "{}")
				invoke("run", "build.ts")
				if !strings.Contains(logs.String(), "Time to stretch!") {
					t.Fatalf("reminder log: %s", &logs)
				}
			case "build":
				if p.Name != "hello" {
					t.Fatalf("project name: %q", p.Name)
				}
				if _, err := exec.LookPath("cc"); err != nil {
					t.Skip("build starter needs cc")
				}
				const command = "nebula run --source src --artifacts .nebula/objects --allow-exec build.ts"
				if !strings.Contains(next, command) {
					t.Fatalf("missing build instructions: %s", next)
				}
				got := invoke(strings.Fields(command)[1:]...)
				var ref artifact.Ref
				if err := json.Unmarshal([]byte(got), &ref); err != nil || !strings.Contains(logs.String(), "Hello, Nebula!") {
					t.Fatalf("build: %s\n%s (%v)", got, &logs, err)
				}
				invoke("export", "--artifacts", ".nebula/objects", ref.Digest, "dist")
				if _, err := os.Stat("dist/hello"); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestInitArguments(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, args := range [][]string{{""}, {"a", "b"}, {"a", "--template"}, {"--template=../build"}, {"a", "--force"}} {
		if err := initProject(args, io.Discard, io.Discard); err == nil {
			t.Fatalf("accepted %q", args)
		}
	}
	var logs bytes.Buffer
	if err := initProject([]string{"a", "--help"}, io.Discard, &logs); !errors.Is(err, flag.ErrHelp) || !strings.Contains(logs.String(), "nebula init") {
		t.Fatalf("help: %v %s", err, &logs)
	}
	if files, err := os.ReadDir("."); err != nil || len(files) != 0 {
		t.Fatalf("unexpected writes: %v (%v)", files, err)
	}
	if err := initProject([]string{"--", "-example"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("-example/build.ts"); err != nil {
		t.Fatal(err)
	}
}

func TestInitExistingDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, path := range []string{"build.test.ts", "fixtures.json", "nebula.ts", "tsconfig.json"} {
		if err := os.WriteFile(path, []byte("keep me"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := initProject([]string{"--template", "build"}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("collision with %q: %v", path, err)
		}
		if files, err := os.ReadDir("."); err != nil || len(files) != 1 {
			t.Fatalf("partial project after collision: %v (%v)", files, err)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != "keep me" {
			t.Fatalf("overwrote %q: %s (%v)", path, data, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(".git", 0700); err != nil {
		t.Fatal(err)
	}
	if err := initProject(nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(".git"); err != nil {
		t.Fatal(err)
	}
}

func TestInitSymlinks(t *testing.T) {
	t.Chdir(t.TempDir())
	outside := t.TempDir()
	if err := os.Symlink(outside, "link"); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, path := range []string{"link/", "link/subdir"} {
		if err := initProject([]string{path}, io.Discard, io.Discard); err == nil {
			t.Fatalf("followed directory symlink in %q", path)
		}
	}
	if err := os.Symlink(outside, "src"); err != nil {
		t.Fatal(err)
	}
	if err := initProject([]string{"--template", "build"}, io.Discard, io.Discard); err == nil {
		t.Fatal("accepted a symlink as the build source")
	}
	if err := os.Symlink(filepath.Join(outside, "missing"), "build.ts"); err != nil {
		t.Fatal(err)
	}
	if err := initProject(nil, io.Discard, io.Discard); err == nil {
		t.Fatal("accepted a dangling file symlink")
	}
	if files, err := os.ReadDir(outside); err != nil || len(files) != 0 {
		t.Fatalf("wrote through a symlink: %v (%v)", files, err)
	}
	if files, err := os.ReadDir("."); err != nil || len(files) != 3 {
		t.Fatalf("changed existing directory: %v (%v)", files, err)
	}
}
