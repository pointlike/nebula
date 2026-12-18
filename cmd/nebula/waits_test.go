package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"nebula/internal/engine"
)

func inspectWaitTree(t *testing.T, path, id string, after int) treeNode {
	t.Helper()
	var out bytes.Buffer
	if err := run(t.Context(), []string{"inspect", "--tree", "--db", path, "--id", id,
		"--after", strconv.Itoa(after)}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var root treeNode
	if err := json.Unmarshal(out.Bytes(), &root); err != nil || strings.Contains(out.String(), "private") ||
		strings.Contains(out.String(), strconv.FormatInt(engine.ChildWake, 10)) {
		t.Fatalf("unexpected tree: %s (%v)", out.String(), err)
	}
	return root
}

func TestInspectTreeWaits(t *testing.T) {
	dir := t.TempDir()
	path, file := filepath.Join(dir, "run.db"), filepath.Join(dir, "job.ts")
	if err := os.WriteFile(file, []byte(`
		import { pipeline, child, all, sleep } from "@nebula/sdk"
		import { signal } from "@nebula/sdk/events"
		const reviewed = signal("review.finished", x => x)
		const review = pipeline("review", () => reviewed({key: "release/42", timeout: "1d"}))
		const branch = pipeline("branch", () => child(review))
		const delay = pipeline("delay", async () => { await sleep("1h"); return 1 })
		const done = pipeline("done", value => value)
		export default pipeline("main", () => all([
			child(branch), child(delay), child(done, "private output")
		]))
	`), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"run", "--id", "root", "--db", path, "--jobs", "1", file}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var wake engine.WaitingError
	if err := json.Unmarshal(out.Bytes(), &wake); err != nil || wake.WakeAt <= 0 || wake.Reason != "child" {
		t.Fatalf("expected suspension: %s (%v)", out.String(), err)
	}
	root := inspectWaitTree(t, path, "root", 0)
	if root.Total != 3 || root.Completed != 1 || len(root.Children) != 3 || root.Waits == nil ||
		root.Waits.PendingChildren != 2 || root.Waits.WakeAt != 0 || root.Waits.ChildReady {
		t.Fatalf("root: %+v, waits %+v", root.Lineage, root.Waits)
	}
	branch, timer, done := root.Children[0], root.Children[1], root.Children[2]
	if branch.Waits == nil || branch.Waits.PendingChildren != 1 || len(branch.Children) != 1 ||
		timer.Waits == nil || timer.Waits.WakeAt != wake.WakeAt || len(timer.Waits.Signals) != 0 || done.Waits != nil {
		t.Fatalf("branch: %+v, timer: %+v, done: %+v", branch.Waits, timer.Waits, done.Waits)
	}
	leaf := branch.Children[0]
	if leaf.Waits == nil || len(leaf.Waits.Signals) != 1 {
		t.Fatalf("missing signal: %+v", leaf.Waits)
	}
	s := leaf.Waits.Signals[0]
	if s.Name != "review.finished" || s.Key != "release/42" || s.Deadline <= wake.WakeAt || s.ReceivedAt != 0 {
		t.Fatalf("unexpected signal: %+v", s)
	}
	// Receipt advances service readiness, not the recorded deadline.
	if err := run(t.Context(), []string{"signal", "--db", path, "--id", "private-id", "--key", s.Key,
		"--data", `"private data"`, leaf.ID, s.Name}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	received := inspectWaitTree(t, path, leaf.ID, 0)
	w := received.Waits
	if received.Children == nil || w == nil || len(w.Signals) != 1 || w.Signals[0].ReceivedAt == 0 ||
		w.WakeAt != s.Deadline || w.Hint == "" {
		t.Fatalf("receipt: %+v", w)
	}
}

func TestInspectTreeOutstandingWork(t *testing.T) {
	store, path := lineageDB(t, `
		INSERT INTO child_runs(parent,invocation,child,name,input_hash,ended,status) VALUES
			('root',1,'done','job','private',1,'passed'),
			('root',2,'remote','job','private',0,''),
			('root',3,'local','job','private',0,''),
			('root',4,'queued','job','private',0,''),
			('root',5,'live','job','private',0,'');
		INSERT INTO events SELECT child,1,'{"kind":"started","at":1}' FROM child_runs WHERE ended=0;
		INSERT INTO events VALUES
			('remote',2,'{"kind":"authorized","authorizations":[{"invocation":3,"number":2,"agent":"builder"}]}'),
			('queued',2,'{"kind":"fired","queued":true,"attempts":[{"invocation":7,"number":2}]}'),
			('local',2,'{"kind":"dispatched","attempts":[{"invocation":5,"number":1,"inputHash":"private"}]}'),
			('live',2,'{"kind":"dispatched","attempts":[{"invocation":4,"number":1}]}');`)
	if _, err := store.Heartbeat(t.Context(), "live", nil); err != nil {
		t.Fatal(err)
	}
	root := inspectWaitTree(t, path, "root", 1)
	if root.Waits == nil || root.Waits.PendingChildren != 4 || !root.Waits.ChildReady || len(root.Children) != 4 {
		t.Fatalf("off-page completion: %+v", root.Waits)
	}
	remote, local := root.Children[0].Waits.Indeterminate, root.Children[1].Waits.Indeterminate
	if remote == nil || remote.Invocation != 3 || remote.Attempt != 2 || remote.Agent != "builder" ||
		local == nil || local.Invocation != 5 || local.Attempt != 1 {
		t.Fatalf("remote: %+v, local: %+v", remote, local)
	}
	queued, live := root.Children[2].Waits, root.Children[3].Waits
	if queued.Indeterminate != nil || queued.Hint == "" || live.Indeterminate != nil || !strings.Contains(live.Hint, "nebula explain") {
		t.Fatalf("queued: %+v, live: %+v", queued, live)
	}
}
