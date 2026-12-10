package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
