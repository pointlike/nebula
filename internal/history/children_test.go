package history

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/engine"
)

func childRequest(parent string, invocation engine.ID) engine.ChildRequest {
	input := []byte(" { \"private\": \"<&>\" }\n")
	return engine.ChildRequest{Invocation: invocation, ID: engine.ChildID(parent, invocation),
		Name: "exec", Input: input, InputHash: hash(input)}
}

func childStart(c engine.ChildRequest) engine.Event {
	return engine.Event{Kind: engine.Started, At: 10, Input: c.Input}
}

func childWait() engine.Event {
	return engine.Event{Kind: engine.Waiting, At: 30, WakeAt: engine.ChildWake, ResumeData: []byte("resume")}
}

func TestChildDeliveryIsAtomicPrivateAndReplayable(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "history.db")
	db := statsDB(t, path)
	a, b := childRequest("root", 1), childRequest("root", 2)
	digest := "sha256:" + strings.Repeat("a", 64)
	a.Input = []byte(`{"private":"` + digest + `"}`)
	a.InputHash = hash(a.Input)
	record(t, db, "root", engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Ready, At: 2, Children: []engine.ChildRequest{a, b},
			Changes: engine.Changes{Invocations: []engine.Invocation{
				{ID: 1, Kind: "child", Name: a.Name}, {ID: 2, Kind: "child", Name: b.Name},
			}}})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = statsDB(t, path)
	pending, err := db.PendingChildren(ctx, "root")
	if err != nil || len(pending) != 2 || pending[0].ID != a.ID || !bytes.Equal(pending[1].Input, b.Input) {
		t.Fatalf("recovered requests: %+v %v", pending, err)
	}
	if err := db.db.QueryRow(`SELECT 1 FROM run_objects WHERE run='root' AND digest=?`, digest).Scan(new(int)); err != nil {
		t.Fatal("unprotected child input:", err)
	}
	if _, err := db.db.Exec(`INSERT INTO pipeline_runs SELECT child,'p','ci','rev',X'' FROM child_runs`); err != nil {
		t.Fatal(err)
	}
	// A child finished after the parent's last poll but before it slept.
	const failure = "private child failure\n"
	record(t, db, b.ID, childStart(b), engine.Event{Kind: engine.Finished, At: 20, Failure: failure, Private: true})
	if err := db.Append(ctx, "root", 2, childWait()); err != nil {
		t.Fatal(err)
	}
	if w, err := db.NextWake(ctx, ""); err != nil || w.ID != "root" || w.Version != 3 || w.Ready != 20 || string(w.Metadata) != "resume" {
		t.Fatalf("lost early completion: %+v %v", w, err)
	}
	output := []byte(` { "kind":"tree", "size":1, "digest":"` + digest + `", "private":true } `)
	record(t, db, a.ID, childStart(a), engine.Event{Kind: engine.Finished, At: 40, ChildOutput: output, OutputHash: hash(output)})
	results, err := db.ChildResults(ctx, "root")
	if err != nil || len(results) != 2 || results[0].Invocation != 2 || results[0].Error != failure ||
		results[1].Invocation != 1 || results[1].Attempt != 0 || !bytes.Equal(results[1].Output, output) {
		t.Fatalf("child outcomes: %+v %v", results, err)
	}
	claim := engine.Event{Kind: engine.ChildCompleted, At: 50, Results: results}
	for _, forged := range []engine.Result{
		{Invocation: 1, Output: []byte("null")},
		{Invocation: 1, Error: string(output)},
		results[0], // duplicate second claim must roll the first one back
	} {
		bad := claim
		bad.Results = []engine.Result{results[0], forged}
		if err := db.Append(ctx, "root", 3, bad); !errors.Is(err, engine.ErrConflict) {
			t.Fatal("accepted forged delivery:", err)
		}
	}
	if _, err := db.db.Exec(`CREATE TRIGGER broken BEFORE INSERT ON checkpoints BEGIN SELECT RAISE(FAIL,'no space'); END`); err != nil {
		t.Fatal(err)
	}
	if err := db.Append(ctx, "root", 3, claim); err == nil {
		t.Fatal("expected checkpoint failure")
	}
	if _, err := db.db.Exec(`DROP TRIGGER broken`); err != nil {
		t.Fatal(err)
	}
	if got, err := db.ChildResults(ctx, "root"); err != nil || len(got) != 2 {
		t.Fatalf("lost result on rollback: %+v %v", got, err)
	}
	if w, err := db.NextWake(ctx, ""); err != nil || w.Ready != 20 {
		t.Fatalf("lost wake on rollback: %+v %v", w, err)
	}
	claim.Results[1].Handler = "exec"
	if err := db.Append(ctx, "root", 3, claim); err != nil {
		t.Fatal(err)
	}
	for _, version := range []int{3, 4} {
		if err := db.Append(ctx, "root", version, claim); !errors.Is(err, engine.ErrConflict) {
			t.Fatalf("duplicate claim at %d: %v", version, err)
		}
	}
	if a, err := db.Activity(ctx, "root"); err != nil || a.At != claim.At {
		t.Fatalf("resumed activity: %+v %v", a, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = statsDB(t, path)
	events, err := db.Load(ctx, "root")
	if err != nil || len(events) != 4 || events[2].WakeAt != engine.ChildWake ||
		events[3].Results[0].Error != failure || !bytes.Equal(events[3].Results[1].Output, output) {
		t.Fatalf("replay: %+v %v", events, err)
	}
	visible, err := db.InspectEvents(ctx, "root", true)
	if err != nil || visible[3].Results[1].Output != nil || visible[3].Results[0].Error == failure {
		t.Fatalf("inspection leaked a result: %+v %v", visible, err)
	}
	if _, err := engine.Inspect(visible); err != nil {
		t.Fatal(err)
	}
	var leaked bool
	err = db.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE instr(body,'private')>0)
		OR EXISTS(SELECT 1 FROM child_runs WHERE delivered=0 OR input IS NOT NULL OR output IS NOT NULL OR failure IS NOT NULL)
		OR EXISTS(SELECT 1 FROM wakeups) OR EXISTS(SELECT 1 FROM run_exports) OR EXISTS(SELECT 1 FROM run_endings)`).Scan(&leaked)
	if err != nil || leaked {
		t.Fatalf("left a payload, wakeup, download grant or completion trigger: %v", err)
	}
}

func TestChildReservationAndPayloadFences(t *testing.T) {
	ctx := t.Context()
	db := statsDB(t, filepath.Join(t.TempDir(), "history.db"))
	a, b := childRequest("root", 1), childRequest("root", 2)
	record(t, db, "root", engine.Event{Kind: engine.Started})
	batch := engine.Event{Kind: engine.Dispatched, Children: []engine.ChildRequest{a, b}}
	if err := db.Append(ctx, a.ID, 0, childStart(a)); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("unreserved start:", err)
	}
	if _, err := db.db.Exec(`CREATE TABLE submissions(run TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	for table, values := range map[string]string{
		"events": `?,1,'{}'`, "submissions": `?`, "retired_runs": `?`,
		"pipeline_runs": `?,'p','ci','rev',X''`, "run_access": `?,'a','b','c'`, "launch_failures": `?,1,2,'failed'`,
	} {
		if _, err := db.db.Exec(`INSERT INTO `+table+` VALUES(`+values+`)`, b.ID); err != nil {
			t.Fatal(err)
		}
		if err := db.Append(ctx, "root", 1, batch); !errors.Is(err, engine.ErrConflict) {
			t.Fatalf("collision with %s: %v", table, err)
		}
		if _, err := db.db.Exec(`DELETE FROM `+table+` WHERE run=?`, b.ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []engine.ChildRequest{childRequest("other", 2), {ID: b.ID, Name: b.Name, Invocation: 2, Input: b.Input, InputHash: "bad"}} {
		if err := db.Append(ctx, "root", 1, engine.Event{Kind: engine.Ready, Children: []engine.ChildRequest{bad}}); err == nil {
			t.Fatal("accepted invalid child")
		}
	}
	if err := db.Append(ctx, "root", 1, batch); err != nil {
		t.Fatal("partial registration survived rollback:", err)
	}
	if err := db.Append(ctx, a.ID, 0, engine.Event{Kind: engine.Started, Input: []byte("null")}); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("started with a different input:", err)
	}
	if _, err := db.db.Exec(`UPDATE child_runs SET input='null' WHERE child=?`, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PendingChildren(ctx, "root"); err == nil {
		t.Fatal("accepted corrupted pending input")
	}
	record(t, db, a.ID, childStart(a))
	if err := db.FailChild(ctx, a.ID, errors.New("late denial")); err != nil {
		t.Fatal(err)
	}
	end := engine.Event{Kind: engine.Finished, At: 20, ChildOutput: []byte("null"), OutputHash: hash([]byte("true"))}
	if err := db.Append(ctx, a.ID, 1, end); err == nil {
		t.Fatal("accepted mismatched output")
	}
	end.ChildOutput = []byte("true")
	if err := db.Append(ctx, a.ID, 1, end); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec(`UPDATE child_runs SET output='null' WHERE child=?`, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ChildResults(ctx, "root"); err == nil {
		t.Fatal("accepted corrupted child result")
	}
}

func TestChildDenialAndCancellationWakeParent(t *testing.T) {
	for _, action := range []string{"deny", "cancel before start", "cancel waiting"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			db := statsDB(t, filepath.Join(t.TempDir(), "history.db"))
			c := childRequest("root", 1)
			record(t, db, "root", engine.Event{Kind: engine.Started},
				engine.Event{Kind: engine.Ready, Children: []engine.ChildRequest{c}}, childWait())
			before, err := db.NextWake(ctx, "")
			if err != nil || before.Ready != engine.ChildWake {
				t.Fatalf("early wake: %+v %v", before, err)
			}
			want := "denied"
			if action == "deny" {
				if err := db.FailChild(ctx, c.ID, errors.New(want)); err != nil {
					t.Fatal(err)
				}
			} else {
				want = context.Canceled.Error()
				if action == "cancel waiting" {
					record(t, db, c.ID, childStart(c), childWait())
				}
				if ok, err := db.RequestCancel(ctx, c.ID, 0); err != nil || !ok {
					t.Fatalf("cancel: %t %v", ok, err)
				}
			}
			if err := db.FailChild(ctx, c.ID, errors.New("later failure")); err != nil {
				t.Fatal(err)
			}
			if err := db.Append(ctx, c.ID, 0, childStart(c)); !errors.Is(err, engine.ErrConflict) {
				t.Fatal("started after settlement:", err)
			}
			if err := db.Snooze(ctx, before, time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			if w, err := db.NextWake(ctx, ""); err != nil || w.ID != "root" || w.Ready > time.Now().UnixMicro() {
				t.Fatalf("missed child wake: %+v %v", w, err)
			}
			got, err := db.ChildResults(ctx, "root")
			if err != nil || len(got) != 1 || got[0].Error != want {
				t.Fatalf("wrong result: %+v %v", got, err)
			}
			if action != "deny" && (got[0].Failure == nil || got[0].Failure.Kind != engine.Canceled) {
				t.Fatal("lost child cancellation")
			}
			if err := db.Append(ctx, "root", 3, engine.Event{Kind: engine.ChildCompleted, Results: got}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
