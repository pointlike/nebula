//go:build unix

package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/scheduler"
)

// Crash after a remote effect, lose an ACK after recovery, and sever a live
// cancellation. Each cut is gated by a protocol message or a worker connection.
func TestRemoteAgentFailures(t *testing.T) {
	t.Setenv("NEBULA_TOKEN", "root")
	t.Setenv("NEBULA_RUN_TOKEN", "")
	t.Setenv("NEBULA_AGENT_TOKEN", "worker")
	t.Setenv("NEBULA_CONFIG_DIR", t.TempDir())
	t.Run("lost-ack", func(t *testing.T) { crashBeforeReceipt(t, false) })
	t.Run("corrupt-spool", func(t *testing.T) { crashBeforeReceipt(t, true) })
	t.Run("lost-cancel", cancelAcrossDisconnect)
	t.Run("cancel-after-effect", cancelAfterEffect)
}

// Hold the completion frame until cancellation has reached the worker.
// The command has already succeeded. Its outcome must still be recorded
// once, even though cancellation wins the race to finish the parent.
func cancelAfterEffect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	db, state := filepath.Join(dir, "runs.db"), filepath.Join(dir, "agent")
	entry, marker := filepath.Join(dir, "finish.ts"), filepath.Join(dir, "marker")
	fleetCheck(t, os.WriteFile(entry, []byte(`
		import { pipeline } from "@nebula/sdk"
		import { exec } from "@nebula/sdk/build"
		export default pipeline("finish", argv => exec("finish", {argv}))
	`), 0600))
	base, _, _ := fleetServer(t, ctx, db)
	_, connect := fleetAgent(t, ctx, base, state)
	l := connect()
	fleetSubmit(t, ctx, base, entry, "race", []string{"sh", "-ec", `printf x >> "$1"`, "finish", marker})
	token := l.start()
	fleetAwait(t, ctx, "durable completion", func() error {
		_, err := os.Stat(filepath.Join(state, "receipts", token))
		return err
	})
	query := coordinatorQuery(t, ctx, base)
	query("root", "/api/control", `{"action":"cancel","id":"race"}`, 200)
	if l.relay(l.server, l.agent, "cancel") != token {
		t.Fatal("canceled the wrong attempt")
	}
	l.settle(token, state)
	store, err := history.Open(ctx, db)
	fleetCheck(t, err)
	defer store.Close()
	d := waitForRun(t, store, "race", engine.Canceled)
	if len(d.Nodes) != 2 || d.Nodes[1].CompletedAttempts != 1 || d.Nodes[1].Failure != nil {
		t.Fatalf("lost successful command outcome: %+v", d.Nodes)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "x" {
		t.Fatalf("expected one effect: %q, %v", data, err)
	}
	events, err := store.Load(ctx, "race")
	fleetCheck(t, err)
	for i, event := range events {
		if terminal := event.Kind == engine.Canceled || event.Kind == engine.Finished; terminal != (i == len(events)-1) {
			t.Fatalf("inconsistent terminal event at %d: %s", i, event.Kind)
		}
	}
}

func crashBeforeReceipt(t *testing.T, corrupt bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	db, state := filepath.Join(dir, "runs.db"), filepath.Join(dir, "agent")
	entry, marker := filepath.Join(dir, "job.ts"), filepath.Join(dir, "effect")
	const source = `
		import {all, child, pipeline, step} from "@nebula/sdk"
		import {exec} from "@nebula/sdk/build"
		const concurrency = {group:"release",limit:1}
		const publish = pipeline("publish", marker => exec("publish", {
			argv:["sh","-ec",'printf x >> "$1"; printf payload > out',"publish",marker],
			outputs:["out"],recovery:"repeat",concurrency
		}))
		export default pipeline("parent", async marker => {
			if (marker) return (await child(publish,marker)).digest
			const probe = step("lineCount",{concurrency,requires:{labels:["host"]}})
			return all([step("log")("probe ready"),probe("probe")])
		})`
	fleetCheck(t, os.WriteFile(entry, []byte(source), 0600))
	base, stop, _ := fleetServer(t, ctx, db)
	stopAgent, connect := fleetAgent(t, ctx, base, state)
	l := connect()
	fleetSubmit(t, ctx, base, entry, "parent", marker)
	token := l.start()
	// Publication and fsync have completed, but the coordinator has
	// never seen the outcome. Neither process gets a graceful shutdown.
	if l.relay(l.agent, nil, "completed") != token {
		t.Fatal("completion for the wrong attempt")
	}
	stopAgent()
	stop()
	l.close()

	receipt := filepath.Join(state, "receipts", token)
	data, err := os.ReadFile(receipt)
	fleetCheck(t, err)
	var spool struct {
		Outcome struct{ Output struct{ Digest string } }
	}
	fleetCheck(t, json.Unmarshal(data, &spool))
	digest := spool.Outcome.Output.Digest
	if digest == "" {
		t.Fatal("missing published result")
	}
	if corrupt {
		fleetCheck(t, os.Truncate(receipt, 1))
	}

	base, _, log := fleetServer(t, ctx, db)
	// Both probe steps enter the scheduler in one batch. The log can
	// run locally but the other must wait for the child's permit.
	fleetSubmit(t, ctx, base, entry, "probe", nil)
	log("probe ready")
	query := coordinatorQuery(t, ctx, base)
	var s scheduler.Snapshot
	raw := query("root", "/api/cluster?run=probe", "", 200)
	if json.Unmarshal([]byte(raw), &s) != nil || len(s.Waiting) != 1 || s.Waiting[0].Reason != "concurrency group limit" {
		t.Fatalf("unreconciled child did not retain the permit: %s", raw)
	}
	_, connect = fleetAgent(t, ctx, base, state)
	l = connect()
	if l.relay(l.agent, l.server, "completed") != token {
		t.Fatal("wrong replayed receipt")
	}
	child := engine.ChildID("parent", 2)
	if corrupt {
		if msg := log(`run "` + child + `": `); !strings.Contains(msg, engine.ErrIndeterminate.Error()) {
			t.Fatalf("corrupt receipt: %s", msg)
		}
	} else {
		// Lose the ACK after commit. A same-session reconnect must
		// retire the duplicate from the ledger without a fresh offer.
		if l.relay(l.server, nil, "ack") != token {
			t.Fatal("wrong receipt acknowledged")
		}
		l.close()
		connect().settle(token, state)
		log(`run "parent" finished`)
	}

	store, err := history.Open(ctx, db)
	fleetCheck(t, err)
	defer store.Close()
	waitForRun(t, store, "probe", "passed")
	events, err := store.Load(ctx, child)
	fleetCheck(t, err)
	trace, err := engine.Inspect(events)
	if err != nil || len(trace.Nodes) != 2 || trace.Nodes[1].Agent != "builder" || trace.Nodes[1].Attempts != 1 {
		t.Fatalf("child: %+v %v", trace, err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "x" {
		t.Fatalf("expected one effect: %q, %v", data, err)
	}
	if corrupt {
		if events[len(events)-1].Kind != engine.Authorized || trace.Nodes[1].CompletedAttempts != 0 {
			t.Fatal("invented outcome for corrupt receipt")
		}
		waitForRun(t, store, "parent", engine.Waiting)
		return
	}
	root, err := store.Load(ctx, "parent")
	fleetCheck(t, err)
	want := fmt.Sprintf("%x", sha256.Sum256([]byte(`"`+digest+`"`)))
	if trace.Status != "passed" || trace.Nodes[1].CompletedAttempts != 1 || len(root) == 0 || root[len(root)-1].OutputHash != want {
		t.Fatalf("lost child result: %+v", trace)
	}
	if got := query("root", "/api/run-artifact?id="+child+"&digest="+digest, "", 200); !strings.Contains(got, "payload") {
		t.Fatal("lost published artifact")
	}
}

func cancelAcrossDisconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	db, state := filepath.Join(dir, "runs.db"), filepath.Join(dir, "agent")
	entry := filepath.Join(dir, "hold.ts")
	fleetCheck(t, os.WriteFile(entry, []byte(`
		import {pipeline} from "@nebula/sdk"
		import {exec} from "@nebula/sdk/build"
		export default pipeline("hold", argv => exec("hold",{argv,env:{NEBULA_TEST_FLEET:"worker"}}))
	`), 0600))
	base, _, _ := fleetServer(t, ctx, db)
	_, connect := fleetAgent(t, ctx, base, state)
	l := connect()
	worker, err := net.Listen("tcp", "127.0.0.1:0")
	fleetCheck(t, err)
	defer worker.Close()
	context.AfterFunc(ctx, func() { worker.Close() })
	argv := []string{os.Args[0], "-test.run=^TestFleetProcess$", "--", worker.Addr().String()}
	fleetSubmit(t, ctx, base, entry, "hold", argv)
	token := l.start()
	c, err := worker.Accept()
	fleetCheck(t, err)
	defer c.Close()

	// Drop cancellation in transit while the command is still blocked.
	query := coordinatorQuery(t, ctx, base)
	query("root", "/api/control", `{"action":"cancel","id":"hold"}`, 200)
	if l.relay(l.server, nil, "cancel") != token {
		t.Fatal("wrong cancellation")
	}
	l.close()
	l = connect()
	if l.relay(l.server, l.agent, "cancel") != token {
		t.Fatal("cancellation lost across reconnect")
	}
	l.settle(token, state)
	deadline, _ := ctx.Deadline()
	fleetCheck(t, c.SetReadDeadline(deadline))
	if _, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("worker still connected: %v", err)
	}
	if matches, err := filepath.Glob(filepath.Join(state, "work-*")); err != nil || len(matches) != 0 {
		t.Fatalf("workspace leak: %v %v", matches, err)
	}
	store, err := history.Open(ctx, db)
	fleetCheck(t, err)
	defer store.Close()
	d := waitForRun(t, store, "hold", engine.Canceled)
	if len(d.Nodes) != 2 || d.Nodes[1].Failure == nil || d.Nodes[1].Failure.Kind != "canceled" || d.Nodes[1].CompletedAttempts != 1 {
		t.Fatalf("unconfirmed cancellation: %+v", d.Nodes)
	}
	var s scheduler.Snapshot
	fleetCheck(t, json.Unmarshal([]byte(query("root", "/api/cluster", "", 200)), &s))
	if len(s.Active) != 0 || s.Total != 0 {
		t.Fatalf("canceled work still scheduled: %+v", s)
	}
}

func fleetCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestFleetProcess(t *testing.T) {
	switch os.Getenv("NEBULA_TEST_FLEET") {
	case "cli":
		fleetCheck(t, run(t.Context(), flag.Args(), io.Discard, os.Stdout))
	case "worker":
		// Its connection lives for the lifetime of the command. Closing
		// the test end also unblocks the command if the test fails.
		c, err := net.DialTimeout("tcp", flag.Arg(0), 5*time.Second)
		fleetCheck(t, err)
		defer c.Close()
		io.Copy(io.Discard, c)
	}
}

// Use the same CLI on either side of a hard stop, including its on-disk state.
func fleetProcess(t *testing.T, ctx context.Context, args ...string) (func(), func(string) string) {
	t.Helper()
	_, stop, log := fleetChild(t, ctx, args...)
	return stop, log
}

func fleetChild(t *testing.T, ctx context.Context, args ...string) (*os.Process, func(), func(string) string) {
	t.Helper()
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestFleetProcess$", "--"}, args...)...)
	cmd.Env = append(os.Environ(), "NEBULA_TEST_FLEET=cli")
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	fleetCheck(t, err)
	fleetCheck(t, cmd.Start())
	stop := sync.OnceFunc(func() {
		err := cmd.Process.Kill()
		cmd.Wait()
		if ctx.Err() == nil && err != nil {
			t.Errorf("kill %s: %v", args[0], err)
		}
	})
	t.Cleanup(stop)
	lines := bufio.NewScanner(out)
	return cmd.Process, stop, func(prefix string) string {
		t.Helper()
		for lines.Scan() {
			if s, ok := strings.CutPrefix(lines.Text(), prefix); ok {
				return s
			}
			t.Log(lines.Text())
		}
		t.Fatalf("%s stopped before %q: %v", args[0], prefix, lines.Err())
		return ""
	}
}

// Drive real peers one frame at a time. A nil destination drops the message.
type fleetLink struct {
	t             *testing.T
	ctx           context.Context
	agent, server *websocket.Conn
}

func (l fleetLink) close() {
	l.server.CloseNow()
	l.agent.CloseNow()
}

func (l fleetLink) relay(from, to *websocket.Conn, want string) string {
	l.t.Helper()
	for {
		kind, data, err := from.Read(l.ctx)
		if err != nil {
			l.t.Fatalf("waiting for %s: %v", want, err)
		}
		var frame struct{ Type, Token string }
		fleetCheck(l.t, json.Unmarshal(data, &frame))
		if frame.Type == "heartbeat" || frame.Type == "log" {
			continue
		}
		if frame.Type != want {
			l.t.Fatalf("want %s, got %s", want, frame.Type)
		}
		if to != nil {
			fleetCheck(l.t, to.Write(l.ctx, kind, data))
		}
		return frame.Token
	}
}

func (l fleetLink) start() string {
	l.t.Helper()
	l.relay(l.server, l.agent, "offer")
	l.relay(l.agent, l.server, "accepted")
	return l.relay(l.server, l.agent, "start")
}

func (l fleetLink) settle(token, state string) {
	l.t.Helper()
	if l.relay(l.agent, l.server, "completed") != token || l.relay(l.server, l.agent, "ack") != token {
		l.t.Fatal("completion and ACK must refer to the original attempt")
	}
	// The close handshake follows consumption of the preceding ACK.
	fleetCheck(l.t, l.agent.Close(websocket.StatusNormalClosure, ""))
	if _, err := os.Stat(filepath.Join(state, "receipts", token)); !os.IsNotExist(err) {
		l.t.Fatalf("receipt not retired: %v", err)
	}
}

func fleetAgent(t *testing.T, ctx context.Context, base, state string) (func(), func() fleetLink) {
	t.Helper()
	target, err := url.Parse(base)
	fleetCheck(t, err)
	mux := http.NewServeMux()
	mux.Handle("/", httputil.NewSingleHostReverseProxy(target)) // real artifact transfers
	incoming := make(chan fleetLink)
	mux.HandleFunc("/api/agent", func(w http.ResponseWriter, r *http.Request) {
		a, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		headers := http.Header{"Authorization": r.Header.Values("Authorization"), "X-Nebula-Agent": r.Header.Values("X-Nebula-Agent")}
		c, _, err := websocket.Dial(ctx, base+"/api/agent", &websocket.DialOptions{HTTPHeader: headers})
		if err != nil {
			a.CloseNow()
			return
		}
		link := fleetLink{t, ctx, a, c}
		select {
		case incoming <- link:
		case <-ctx.Done():
			link.close()
		}
	})
	proxy := httptest.NewServer(mux)
	t.Cleanup(proxy.Close)
	stop, _ := fleetProcess(t, ctx, "agent", "--name", "builder", "--slots", "1", "--dir", state, "--connect", proxy.URL, "--allow-exec")
	return stop, func() fleetLink {
		t.Helper()
		select {
		case l := <-incoming:
			t.Cleanup(l.close)
			l.relay(l.agent, l.server, "register")
			l.relay(l.server, l.agent, "welcome")
			l.relay(l.agent, l.server, "ready")
			return l
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return fleetLink{}
		}
	}
}

func fleetServer(t *testing.T, ctx context.Context, db string) (string, func(), func(string) string) {
	t.Helper()
	stop, log := fleetProcess(t, ctx, "serve", "--db", db, "--listen", "127.0.0.1:0", "--labels", "host",
		"--no-local-exec", "--allow-exec", "--artifacts", filepath.Join(filepath.Dir(db), "objects"))
	return log("Nebula coordinator: "), stop, log
}

func fleetSubmit(t *testing.T, ctx context.Context, base, entry, id string, arg any) {
	t.Helper()
	input, err := json.Marshal(arg)
	fleetCheck(t, err)
	args := []string{"run", "--server", base, "--remote", "--detach", "--id", id, "--input", string(input), entry}
	fleetCheck(t, run(ctx, args, io.Discard, io.Discard))
}
