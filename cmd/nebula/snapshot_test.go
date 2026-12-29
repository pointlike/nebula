package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"nebula/internal/artifact"
	"nebula/internal/engine"
)

func TestSnapshotReadGrant(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll("data/packages/app", 0700); err != nil {
		t.Fatal(err)
	}
	devWrite(t, "data/packages/app/file", "selected")
	devWrite(t, "data/other", "unrelated")
	devWrite(t, "job.ts", `
		import { pipeline } from "@nebula/sdk"
		import { snapshot } from "@nebula/sdk/build"
		export default pipeline("job", p => snapshot(p.folder))
	`)
	ctx := t.Context()
	args := []string{"run", "job.ts", "--input", `{"folder":"packages/app"}`, "--artifacts", "objects"}
	if err := run(ctx, args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), `"snapshot" is not registered`) {
		t.Fatalf("snapshot without a read grant: %v", err)
	}
	var out bytes.Buffer
	if err := run(ctx, append(args, "--allow-read", "data"), &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var ref artifact.Ref
	if err := json.Unmarshal(out.Bytes(), &ref); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"export", "--artifacts", "objects", ref.Digest, "out"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir("out"); err != nil || len(files) != 1 || files[0].Name() != "file" {
		t.Fatalf("expected only the selected directory's contents: %v, %v", files, err)
	}
}

func TestSnapshotRequiresPathString(t *testing.T) {
	var profile engine.Run
	host := grants{buildOptions: buildOptions{allowRead: t.TempDir(), artifacts: t.TempDir()}}
	if err := host.configureRun(&profile, io.Discard, ""); err != nil {
		t.Fatal(err)
	}
	// A manual step("snapshot") call bypasses the SDK helper.
	for _, payload := range []string{`null`, `""`, `["."]`, `{"path":"."}`, `42`, `"../src"`, `"/src"`} {
		if _, err := profile.Steps["snapshot"](t.Context(), json.RawMessage(payload)); !engine.IsInvalidInput(err) {
			t.Errorf("snapshot(%s): %v", payload, err)
		}
	}
}

func TestReadGrantFlags(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("NEBULA_TOKEN", "test-admin")
	t.Setenv("NEBULA_RUN_TOKEN", "")
	t.Setenv("NEBULA_POSTGRES_URL", "")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"run", "job.ts", "--source", "data"}, "flag provided but not defined"},
		{[]string{"run", "job.ts", "--allow-read", "data", "--allow-read", "other"}, "single nonempty"},
		{[]string{"run", "job.ts", "--allow-read", "data"}, "require --artifacts"},
		{[]string{"run", "job.ts", "--allow-read", "data", "--artifacts", "data/objects"}, "outside --allow-read"},
		{[]string{"check", "job.ts", "--allow-read", "./data", "--artifacts", "data/objects"}, "outside --allow-read"},
		{[]string{"run", "job.ts", "--remote", "--allow-read", "data"}, "coordinator's database and host grants"},
		{[]string{"agent", "--allow-read", "data"}, "flag provided but not defined"},
		{[]string{"serve", "--listen", "127.0.0.1:0", "--postgres", "--replica", "one", "--no-local-exec", "--allow-read", "data"}, "without --allow-read"},
	} {
		if err := run(t.Context(), tc.args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: expected %q, got %v", tc.args, tc.want, err)
		}
	}
}
