package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/engine"
)

func TestManifest(t *testing.T) {
	const content = "one\ntwo"
	path := filepath.Join(t.TempDir(), "sample.txt")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	const example = "../../examples/manifest.ts"
	var out, logs bytes.Buffer
	if err := run(t.Context(), []string{"run", example}, &out, &logs); err == nil || !strings.Contains(err.Error(), "readText") {
		t.Fatalf("without file grant: %v", err)
	}
	err := run(t.Context(), []string{"run", "--file", path, "--input", `{"label":"test"}`, example}, &out, &logs)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`{"label":"test","digest":"%x","lines":2}`, sha256.Sum256([]byte(content)))
	if strings.TrimSpace(out.String()) != want || logs.String() != "test: 2 lines\n" {
		t.Fatalf("stdout = %q, logs = %q", out.String(), logs.String())
	}
}

func TestNamedRun(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "text")
	if err := os.WriteFile(path, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, logs bytes.Buffer
	invoke := func(action string, flags ...string) error {
		out.Reset()
		logs.Reset()
		args := []string{action, "--db", filepath.Join(dir, "runs.db"), "--id", "sample"}
		if action != "inspect" {
			args = append(args, "--file", path)
			args = append(args, flags...)
			args = append(args, "../../examples/manifest.ts")
		}
		return run(t.Context(), args, &out, &logs)
	}
	if err := invoke("run"); err != nil {
		t.Fatal(err)
	}
	want := out.String()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := invoke("resume", "--input", `{"label":"changed"}`); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("expected input mismatch, got %v", err)
	}
	if err := invoke("resume"); err != nil || out.String() != want || logs.Len() != 0 {
		t.Fatalf("resume: %v, result = %q, logs = %q", err, out.String(), logs.String())
	}
	if err := invoke("inspect"); err != nil {
		t.Fatal(err)
	}
	var trace engine.Trace
	if err := json.Unmarshal(out.Bytes(), &trace); err != nil || trace.Status != "passed" || len(trace.Nodes) != 6 {
		t.Fatalf("inspect: %v, result = %s", err, out.String())
	}
}

func TestLocalModuleRootAndReplay(t *testing.T) {
	base := t.TempDir()
	db := filepath.Join(base, "history.db")
	write := func(name, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const main = `import { count } from "../lib.js"; export default () => count`
	root := filepath.Join(base, "first")
	entry := filepath.Join(root, "pipelines", "main.ts")
	write(entry, main)
	write(filepath.Join(root, "lib.js"), `export const count = 42`)
	var out, logs bytes.Buffer
	invoke := func(action string, flags ...string) error {
		out.Reset()
		args := []string{action, "--db", db, "--id", "modules"}
		args = append(args, flags...)
		return run(t.Context(), append(args, entry), &out, &logs)
	}
	if err := invoke("run"); err == nil || !strings.Contains(err.Error(), "module root") {
		t.Fatalf("default root must be the entry directory: %v", err)
	}
	if err := invoke("run", "--module-root", filepath.Join(base, "elsewhere")); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("entry outside explicit root: %v", err)
	}
	if err := invoke("run", "--module-root", root); err != nil || out.String() != "42\n" {
		t.Fatalf("run with wider module root: %s, %v", out.String(), err)
	}
	// The same executable bundle in another checkout must replay. Editing
	// an imported module must fail before any new effects can start.
	root = filepath.Join(base, "second")
	entry = filepath.Join(root, "pipelines", "main.ts")
	write(entry, main)
	write(filepath.Join(root, "lib.js"), `export const count = 42`)
	if err := invoke("resume", "--module-root", root); err != nil || out.String() != "42\n" {
		t.Fatalf("resume in a different directory: %s, %v", out.String(), err)
	}
	write(filepath.Join(root, "lib.js"), `export const count = 43`)
	if err := invoke("resume", "--module-root", root); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("changed import: %v", err)
	}
}

func TestModuleSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, "outside.js")
	if err := os.WriteFile(target, []byte("export default () => 1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "link.js")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "dir")); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []string{"./link.js", "./dir/outside.js"} {
		entry := filepath.Join(root, "entry.ts")
		if err := os.WriteFile(entry, []byte(`export { default } from "`+spec+`"`), 0600); err != nil {
			t.Fatal(err)
		}
		var out, logs bytes.Buffer
		if err := run(t.Context(), []string{"run", entry}, &out, &logs); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("import %q: %v", spec, err)
		}
	}
}
