package qualification

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestReleaseRestore(t *testing.T) {
	binary := candidate(t)
	dir := workloadDir(t)
	cli := workloadRunner(t, dir, binary)
	first := cli
	prior := os.Getenv("NEBULA_QUALIFY_PRIOR")
	upgrade := os.Getenv("NEBULA_QUALIFY_PROFILE") != "smoke"
	if upgrade {
		if !filepath.IsAbs(prior) || prior == binary {
			t.Fatal("expected a separate prior CLI at an absolute path")
		}
		first = workloadRunner(t, dir, prior)
		// The default prior can be this same source with a different label.
		// Exercise this pair of builds only within their declared epochs.
		var before, after struct {
			Version          string
			Storage, History int
		}
		workloadJSON(t, first("version", "--json"), &before)
		workloadJSON(t, cli("version", "--json"), &after)
		if before.Storage < 1 || before.History < 1 || before.Storage != after.Storage || before.History != after.History {
			t.Fatalf("incompatible standalone epochs: %+v -> %+v", before, after)
		}
		t.Logf("standalone restore: %s -> %s -> %s", before.Version, after.Version, before.Version)
	}

	waiting := workloadBuild(first, "run", "release", "release.ts")
	var beforeWait, restoredWait struct {
		Status, Reason string
		WakeAt         int64
	}
	workloadJSON(t, waiting, &beforeWait)
	if beforeWait.Status != "waiting" || beforeWait.Reason != "signal" || beforeWait.WakeAt <= time.Now().UnixMicro() || waiting.logs != "packaged\n" {
		t.Fatalf("expected one package and a review wait: %+v", waiting)
	}
	first("pin", "--db", workloadDB, "release")
	workloadRestore(t, dir, first, cli, "restore")
	workloadStorage(t, cli, 1)

	// The release must use the restored bundle even after a checkout change.
	if err := os.WriteFile(filepath.Join(dir, "src/shop/title.txt"), []byte("Changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	restored := workloadBuild(cli, "resume", "release", "release.ts")
	workloadJSON(t, restored, &restoredWait)
	if restoredWait != beforeWait || restored.logs != "" {
		t.Fatalf("restored wait changed or repeated work: %+v", restored)
	}
	for _, want := range []string{"accepted", "duplicate"} {
		receipt := cli("signal", "--db", workloadDB, "--id", "decision-1", "--key", "stable",
			"--data", `"approve"`, "release", "review")
		var status struct{ Status string }
		workloadJSON(t, receipt, &status)
		if status.Status != want {
			t.Fatalf("signal: got %s, want %s", receipt.out, want)
		}
	}
	start := time.Now()
	done := workloadBuild(cli, "resume", "release", "release.ts")
	t.Logf("metric restore_resume_ms=%v", time.Since(start).Milliseconds())
	var result struct{ Decision, Digest string }
	workloadJSON(t, done, &result)
	if result.Decision != "approve" || done.logs != "published\n" {
		t.Fatalf("expected one publication: %+v", done)
	}
	replay := func(run workloadCLI) {
		t.Helper()
		if got := workloadBuild(run, "resume", "release", "release.ts"); got.out != done.out || got.logs != "" {
			t.Fatalf("completed replay changed or repeated work: %+v", got)
		}
		workloadExport(t, run, result.Digest, "release.txt", "stable: Shop\n")
	}
	replay(cli)
	workloadRetention(t, cli)
	replay(cli)
	if upgrade {
		// Restore the candidate's completed checkpoint under the prior CLI.
		workloadRestore(t, dir, cli, first, "rollback")
		workloadStorage(t, first, 1)
		replay(first)
	}
}

func workloadRestore(t *testing.T, dir string, from, to workloadCLI, name string) {
	t.Helper()
	file := name + ".nebula"
	from("backup", "--db", workloadDB, "--artifacts", workloadStore, file)
	info, err := os.Stat(filepath.Join(dir, file))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("metric %s_backup_bytes=%v", name, info.Size())
	// All subprocesses have exited. Move the DB, sidecars and objects together
	// and restore to empty targets at the original absolute grant paths.
	state := filepath.Join(dir, "state")
	if err := os.Rename(state, state+"."+name); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	to("restore", "--db", workloadDB, "--artifacts", workloadStore, file)
	t.Logf("metric %s_ms=%v", name, time.Since(start).Milliseconds())
	to("doctor", "--db", workloadDB, "--artifacts", workloadStore)
	to("verify", "--db", workloadDB, "--artifacts", workloadStore)
}

func workloadStorage(t *testing.T, cli workloadCLI, runs int) {
	t.Helper()
	var storage struct {
		Runs, Pins int
		PinnedRuns []string
	}
	workloadJSON(t, cli("storage", "--db", workloadDB, "--artifacts", workloadStore, "--json"), &storage)
	if storage.Runs != runs || storage.Pins != 1 || !slices.Equal(storage.PinnedRuns, []string{"release"}) {
		t.Fatalf("expected %d runs with release pinned: %+v", runs, storage)
	}
}

func workloadRetention(t *testing.T, cli workloadCLI) {
	t.Helper()
	// Give retention a whole disposable tree: root, two sites, four renders.
	const disposable = 1 + 2 + 4
	workloadBuild(cli, "run", "preview", "sites.ts")
	// Even terminal runs keep their last heartbeat. Let the five-second
	// activity grace expire so only the pin protects the completed release.
	select {
	case <-time.After(5 * time.Second):
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	args := []string{"prune", "--db", workloadDB, "--artifacts", workloadStore, "--older-than", "1s", "--json"}
	for _, apply := range []bool{false, true} {
		if apply {
			workloadStorage(t, cli, disposable+1) // preview left history intact
			args = append(args, "--apply")
		}
		var summary struct {
			Applied bool
			Runs    int
		}
		workloadJSON(t, cli(args...), &summary)
		if summary.Applied != apply || summary.Runs != disposable {
			t.Fatalf("prune apply=%t: %+v", apply, summary)
		}
	}
	cli("compact", "--db", workloadDB)
	cli("verify", "--db", workloadDB, "--artifacts", workloadStore)
	workloadStorage(t, cli, 1)
}
