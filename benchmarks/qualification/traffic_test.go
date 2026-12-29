package qualification

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

const trafficSource = `
import { pipeline } from "@nebula/sdk"
import { exec } from "@nebula/sdk/build"

export default pipeline("traffic", async (id: string) => {
  const group = id === "long" ? "long" : "short"
  await exec(id, {
    concurrency: { group, limit: 1 },
    argv: ["sh", "-ec", 'echo "$1"; i=0; while [ -f "$2" ]; do i=$((i+1)); [ "$i" -lt 3000 ] || exit 1; sleep 0.01; done',
           "traffic", id, %q + "/" + group],
  })
  return "done:" + id
})
`

func TestReleaseTraffic(t *testing.T) {
	cli := candidate(t)
	n, clients, timeout := 6, 2, 8*time.Second
	switch os.Getenv("NEBULA_QUALIFY_PROFILE") {
	case "smoke":
	case "standard":
		n, clients = 12, 4
	case "extended":
		n, clients, timeout = 20, 6, 20*time.Second
	case "soak":
		n, clients, timeout = 32, 8, 30*time.Second
	default:
		t.Fatal("unknown qualification profile")
	}

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	var long, burst sync.WaitGroup
	defer func() { cancel(); burst.Wait(); long.Wait() }()
	for name, data := range map[string]string{"traffic.ts": fmt.Sprintf(trafficSource, dir), "long": "", "short": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	release := func(group string) {
		if err := os.Remove(filepath.Join(dir, group)); err != nil {
			t.Fatal(err)
		}
	}
	command := func(credential string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, cli, args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "TMPDIR=" + dir, "GOMAXPROCS=2",
			"NEBULA_CONFIG_DIR=" + filepath.Join(dir, "config"), credential}
		return cmd
	}
	token := rand.Text()
	admin, worker := "NEBULA_TOKEN="+token, "NEBULA_AGENT_TOKEN="+rand.Text()
	server := command(admin, "serve", "--listen", "127.0.0.1:0", "--db", "runs.db",
		"--artifacts", "objects", "--allow-exec", "--no-local-exec", "--shutdown-grace", "0s")
	server.Env = append(server.Env, worker)
	base := startPeer(t, ctx, server, "Nebula coordinator: ", nil)
	startPeer(t, ctx, command(worker, "agent", "--connect", base, "--name", "builder",
		"--dir", "agent", "--allow-exec", "--cpu", "3", "--slots", "3"), "Agent builder connected to ", nil)

	client := &http.Client{
		Transport:     &http.Transport{},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	get := func(path string, dst any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s: HTTP %d", path, resp.StatusCode)
		}
		return json.NewDecoder(resp.Body).Decode(dst)
	}
	run := func(id string) {
		out, err := command(admin, "run", "--remote", "--server", base, "--id", id,
			"--input", strconv.Quote(id), "traffic.ts").Output()
		var result string
		if err != nil || json.Unmarshal(out, &result) != nil || result != "done:"+id {
			t.Errorf("%s: expected its own completion result: %v", id, err)
			cancel()
		}
	}

	// A committed stdout line proves the command is executing on the agent.
	long.Go(func() { run("long") })
	const history = "/api/runs?history=1"
	for {
		var page trafficPage
		if err := get(history, &page); err != nil {
			t.Fatal("waiting for long command:", err)
		}
		if len(page.Runs) == 1 && page.Runs[0].ID == "long" && page.Runs[0].LogCursor > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Leave a spare slot. A waiter must be blocked by the shared short
	// permit. Open that gate with the readers, keeping the long one shut.
	expected := map[string]bool{"long": true}
	times := make([]time.Duration, n)
	start := time.Now()
	for i := range times {
		id := fmt.Sprintf("short-%d", i)
		expected[id] = true
		burst.Go(func() {
			run(id)
			times[i] = time.Since(start)
		})
	}
	for {
		var state trafficCluster
		if err := get("/api/cluster", &state); err != nil {
			t.Fatal("waiting for contention:", err)
		}
		if len(state.Active) == 2 && len(state.Waiting) > 0 && state.Waiting[0].Reason == "concurrency group limit" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	visits := make([]time.Duration, clients)
	firstRead := make(chan struct{}, clients)
	for i := range visits {
		burst.Go(func() {
			begin := time.Now()
			var page trafficPage
			err := get(history, &page)
			firstRead <- struct{}{}
			if err != nil {
				t.Error(err)
				return
			}
			index := slices.IndexFunc(page.Runs, func(r trafficRun) bool { return r.ID == "long" })
			if len(page.Runs) < 2 || index < 0 {
				t.Error("live history missing long command or burst")
				return
			}
			if _, err := trafficInspect(get, page.Runs[index], "running"); err != nil {
				t.Error(err)
			}
			visits[i] = time.Since(begin)
		})
	}
	<-firstRead
	release("short")
	burst.Wait()
	if t.Failed() {
		return
	}
	release("long")
	long.Wait()

	var page trafficPage
	if err := get(history, &page); err != nil || len(page.Runs) != n+1 {
		t.Fatalf("final history: %d runs, want %d: %v", len(page.Runs), n+1, err)
	}
	var queues []time.Duration
	for _, row := range page.Runs {
		if !expected[row.ID] {
			t.Fatalf("unexpected or repeated run %q", row.ID)
		}
		delete(expected, row.ID)
		queue, err := trafficInspect(get, row, "passed")
		if err != nil {
			t.Fatal(err)
		}
		if row.ID != "long" {
			queues = append(queues, queue)
		}
	}
	var state trafficCluster
	if err := get("/api/cluster", &state); err != nil || len(state.Runs)+len(state.Active)+len(state.Waiting) != 0 {
		t.Fatalf("cluster did not drain: runs=%d active=%d waiting=%d: %v", len(state.Runs), len(state.Active), len(state.Waiting), err)
	}

	// CLI launch through last short reply, excluding startup and final checks.
	p95 := func(samples []time.Duration) float64 {
		slices.Sort(samples)
		return float64(samples[(len(samples)*95-1)/100]) / float64(time.Millisecond)
	}
	t.Logf("metric traffic_short_runs=%v", n)
	t.Logf("metric traffic_dashboard_clients=%v", clients)
	t.Logf("metric traffic_runs_per_second=%v", float64(n)/slices.Max(times).Seconds())
	t.Logf("metric traffic_run_p95_ms=%v", p95(times))
	t.Logf("metric traffic_queue_p95_ms=%v", p95(queues))
	t.Logf("metric traffic_dashboard_visit_p95_ms=%v", p95(visits))
}

type trafficCluster struct {
	Runs, Active []json.RawMessage
	Waiting      []struct{ Reason string }
}

type trafficRun struct {
	ID, Status         string
	EndedAt, LogCursor int64
}

type trafficPage struct{ Runs []trafficRun }

func trafficInspect(get func(string, any) error, run trafficRun, want string) (time.Duration, error) {
	var detail struct {
		Status      string
		Invocations []struct {
			Name, Agent, Status          string
			ID, Attempts                 int
			QueuedAt, StartedAt, QueueUs int64
		}
	}
	var output struct {
		Cursor int64
		Logs   []struct {
			ID, Attempt  int
			Stream, Text string
		}
	}
	if err := get("/api/run?id="+run.ID, &detail); err != nil {
		return 0, err
	}
	if err := get("/api/logs?id="+run.ID, &output); err != nil {
		return 0, err
	}
	if run.Status != want || (run.EndedAt == 0) != (want == "running") || detail.Status != want || len(detail.Invocations) != 2 {
		return 0, fmt.Errorf("%s: history=%s detail=%s nodes=%d, want %s", run.ID, run.Status, detail.Status, len(detail.Invocations), want)
	}
	step := detail.Invocations[1]
	if step.Name != run.ID || step.Agent != "builder" || step.Status != want || step.Attempts != 1 ||
		step.QueuedAt == 0 || step.StartedAt == 0 || step.QueueUs != max(0, step.StartedAt-step.QueuedAt) {
		return 0, fmt.Errorf("%s: unexpected command %+v", run.ID, step)
	}
	if output.Cursor == 0 || output.Cursor != run.LogCursor || len(output.Logs) != 1 ||
		output.Logs[0].ID != step.ID || output.Logs[0].Attempt != 1 ||
		output.Logs[0].Stream != "stdout" || output.Logs[0].Text != run.ID+"\n" {
		return 0, fmt.Errorf("%s: missing or incorrect log receipt (cursor %d, listed %d)", run.ID, output.Cursor, run.LogCursor)
	}
	return time.Duration(step.QueueUs) * time.Microsecond, nil
}
