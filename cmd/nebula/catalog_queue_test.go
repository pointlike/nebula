package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWatchedPipelineQueue(t *testing.T) {
	dir := t.TempDir()
	c := sourceCoordinator(t)
	c.logs = io.Discard
	api := newCatalogAPI(c, []string{dir})
	if err := os.WriteFile(filepath.Join(dir, "nebula.json"), []byte(`{"name":"app","pipelines":{"job":"job.ts"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	refresh := func(queue string) string {
		t.Helper()
		source := `import {pipeline} from "@nebula/sdk"; export default pipeline("job", () => 1, {queue:"` + queue + `"})`
		if err := os.WriteFile(filepath.Join(dir, "job.ts"), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		api.refresh()
		current, _, err := api.store.Current(t.Context(), "app", "job")
		if err != nil {
			t.Fatal(err)
		}
		return current
	}
	first := refresh("future")
	if got := refresh("release/linux"); got != first || len(api.diagnostics) != 1 || !strings.Contains(api.diagnostics[0], "Invalid run queue") {
		t.Fatalf("invalid edit: current %q, want %q; diagnostics %v", got, first, api.diagnostics)
	}
	if got := refresh("release.linux_2-x"); got == first || len(api.diagnostics) != 0 {
		t.Fatalf("valid edit: current %q, diagnostics %v", got, api.diagnostics)
	}
}
