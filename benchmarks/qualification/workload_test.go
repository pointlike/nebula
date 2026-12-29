package qualification

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	workloadDB    = "state/runs.db"
	workloadStore = "state/objects"
)

type workloadResult struct{ out, logs string }
type workloadCLI func(...string) workloadResult

func workloadDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/workload")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "state"), 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func workloadRunner(t *testing.T, dir, binary string) workloadCLI {
	return func(args ...string) workloadResult {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), binary, args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir,
			"NEBULA_CONFIG_DIR=" + filepath.Join(dir, "config")}
		var logs bytes.Buffer
		cmd.Stderr = &logs
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s %q: %v\n%s%s", binary, args, err, out, logs.String())
		}
		return workloadResult{string(out), logs.String()}
	}
}

func workloadJSON(t *testing.T, result workloadResult, dst any) {
	t.Helper()
	if err := json.Unmarshal([]byte(result.out), dst); err != nil {
		t.Fatalf("decode CLI output: %v\n%s%s", err, result.out, result.logs)
	}
}

func workloadBuild(cli workloadCLI, op, id, file string) workloadResult {
	return cli(op, "--db", workloadDB, "--id", id, "--jobs", "2", "--allow-exec",
		"--allow-read", "src", "--artifacts", workloadStore, file)
}

func workloadExport(t *testing.T, cli workloadCLI, digest, file, want string) {
	t.Helper()
	dest := filepath.Join(t.TempDir(), "export")
	cli("export", "--artifacts", workloadStore, digest, dest)
	got, err := os.ReadFile(filepath.Join(dest, file))
	if err != nil || string(got) != want {
		t.Fatalf("%s %s: got %q (%v), want %q", digest, file, got, err, want)
	}
}

func TestReleaseWorkloads(t *testing.T) {
	binary := candidate(t)
	dir := workloadDir(t)
	cli := workloadRunner(t, dir, binary)
	var cold [4]string
	var build workloadResult
	for _, id := range []string{"cold", "warm", "incremental"} {
		shop := "Shop"
		if id == "incremental" {
			shop = "Winter sale"
			if err := os.WriteFile(filepath.Join(dir, "src/shop/title.txt"), []byte(shop+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		start := time.Now()
		build = workloadBuild(cli, "run", id, "sites.ts")
		t.Logf("metric workload_%s_ms=%v", id, time.Since(start).Milliseconds())
		var pages []struct{ Site, Platform, Digest string }
		workloadJSON(t, build, &pages)
		if len(pages) != len(cold) {
			t.Fatalf("%s: wrong page count: %s", id, build.out)
		}
		hits := strings.Count(build.logs, "cache hit:")
		renders := strings.Count(build.logs, "render:")
		if hits+renders != len(pages) {
			t.Fatalf("%s: expected one render or hit per page: %s", id, build.logs)
		}
		for i, pkg := range []struct{ site, title string }{{"shop", shop}, {"docs", "Documentation"}} {
			site := pkg.site
			if strings.Count(build.logs, "staged:"+site+"\n") != 1 {
				t.Fatalf("%s: expected one workspace per site: %s", id, build.logs)
			}
			changed := id == "incremental" && site == "shop"
			want := 0
			if id == "cold" || changed {
				want = 1
			}
			for j, platform := range []string{"desktop", "mobile"} {
				n := 2*i + j
				page := pages[n]
				if page.Site != site || page.Platform != platform {
					t.Fatalf("%s: unexpected matrix output: %s", id, build.out)
				}
				if id == "cold" {
					cold[n] = page.Digest
				} else if (page.Digest != cold[n]) != changed {
					t.Fatalf("%s: unexpected digest for %s/%s: %s -> %s", id, site, platform, cold[n], page.Digest)
				}
				if strings.Count(build.logs, "render:"+site+":"+platform+"\n") != want {
					t.Fatalf("%s: expected %d renders for %s/%s: %s", id, want, site, platform, build.logs)
				}
				workloadExport(t, cli, page.Digest, "index.html",
					fmt.Sprintf("<html class=\"%s\"><title>%s | Orbit</title></html>\n", platform, pkg.title))
			}
		}
		t.Logf("metric workload_%s_cache_hits=%v", id, hits)
		t.Logf("metric workload_%s_render_count=%v", id, renders)
	}

	// Confirm that both levels actually ran as distinct, completed child runs.
	type workloadTree struct {
		Completed int
		Children  []workloadTree
	}
	var tree workloadTree
	workloadJSON(t, cli("inspect", "--db", workloadDB, "--id", "incremental", "--tree"), &tree)
	if tree.Completed != 2 || len(tree.Children) != 2 || tree.Children[0].Completed != 2 || tree.Children[1].Completed != 2 {
		t.Fatalf("incomplete build tree: %+v", tree)
	}
	if got := workloadBuild(cli, "resume", "incremental", "sites.ts"); got.out != build.out || got.logs != "" {
		t.Fatalf("replayed build changed or repeated work: %+v", got)
	}
}
