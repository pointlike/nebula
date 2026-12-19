package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/maintenance"
)

func TestStandalonePackageReplay(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runs.db")
	write := func(name, text string) string {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	entry := write("build.ts", `
		import { pipeline } from "@nebula/sdk"
		import { label } from "@demo/labels"
		import { value } from "./local.ts"
		export default pipeline("build", () => label(value))`)
	write("local.ts", `export const value = "original"`)
	const pkg = "node_modules/@demo/labels/"
	write(pkg+"package.json", `{"name":"@demo/labels","exports":{".":{"nebula":"./index.js"}}}`)
	write(pkg+"index.js", `
		import { log, lineCount } from "@nebula/sdk/steps"
		export async function label(value) {
			await log("first effect")
			return value + ":" + await lineCount(value)
		}`)
	var out, logs strings.Builder
	invoke := func(action string) error {
		t.Helper()
		out.Reset()
		logs.Reset()
		return run(t.Context(), []string{action, "--id", "pkg", "--db", path, "--previews", entry}, &out, &logs)
	}
	if err := invoke("run"); err != nil || logs.String() != "first effect\n" || strings.TrimSpace(out.String()) != `"original:1"` {
		t.Fatal(out.String(), logs.String(), err)
	}
	want := out.String()
	write(pkg+"index.js", `throw Error("upgraded package was evaluated")`)
	for _, removed := range []bool{false, true} {
		if removed {
			if err := os.RemoveAll(filepath.Join(dir, "node_modules")); err != nil {
				t.Fatal(err)
			}
		}
		if err := invoke("resume"); err != nil || logs.Len() != 0 || out.String() != want {
			t.Fatal(out.String(), logs.String(), err)
		}
	}
	write("local.ts", `export const value = "changed"`)
	if err := invoke("resume"); !errors.Is(err, engine.ErrDiverged) || logs.Len() != 0 {
		t.Fatalf("local edit bypassed replay fence: %v", err)
	}
	ctx := t.Context()
	// Unlike resume, a new attempt uses both the original local files and
	// the original npm closure, even after the installation disappears.
	out.Reset()
	if err := run(ctx, []string{"rerun", "pkg", "--db", path, "--id", "again"}, &out, &logs); err != nil || logs.String() != "first effect\n" || out.String() != want {
		t.Fatalf("rerun: %v, output %q, logs %q", err, out.String(), logs.String())
	}
	if err := maintenance.Check(ctx, path, "", true); err != nil {
		t.Fatal(err)
	}
	db, err := maintenance.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var start, data string
	if err := db.QueryRowContext(ctx, `SELECT body,value FROM events JOIN checkpoints USING(run,seq)
		WHERE run='pkg' AND seq=1`).Scan(&start, &data); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(start, "first effect") || strings.Contains(start, "original") || !strings.Contains(data, "first effect") || !strings.Contains(data, "original") {
		t.Fatal("the complete original source closure should be private")
	}
	if _, err := db.ExecContext(ctx, `UPDATE checkpoints SET value='{}' WHERE run='pkg' AND seq=1`); err != nil {
		t.Fatal(err)
	}
	if err := invoke("resume"); err == nil || !strings.Contains(err.Error(), "checkpoint") {
		t.Fatalf("accepted corrupted package closure: %v", err)
	}
	if err := maintenance.Check(ctx, path, "", true); err == nil {
		t.Fatal("verification ignored damaged package checkpoint")
	}
}
