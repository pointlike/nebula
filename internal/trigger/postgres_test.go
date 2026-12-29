package trigger_test

import (
	"errors"
	"testing"
	"time"

	"nebula/internal/access"
	"nebula/internal/catalog"
	"nebula/internal/pgtest"
)

func TestPostgres(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T, string)
	}{
		{"Schedule", testSchedule},
		{"Completion", testCompletion},
		{"Webhook", testCodeTrigger},
		{"WebhookReceiptFences", testWebhookReceiptFences},
		{"SharedReceipt", testSharedReceipt},
		{"Removal", testSourceBoundsAndRemoval},
		{"Signals", testSignals},
		{"AutomationHistory", testAutomationHistory},
		{"AutomationSignal", testAutomationSignal},
		{"Access", testCatalogAccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(t, pgtest.Path(t))
		})
	}
}

func testCatalogAccess(t *testing.T, path string) {
	ctx := t.Context()
	_, ledger, _ := fixtureAt(t, path)
	c, auth := ledger.Catalog, ledger.Access
	list, err := c.List(ctx)
	if err != nil || len(list) != 2 {
		t.Fatal(list, err)
	}
	cfg := list[0].Settings
	cfg.AllowRun = true
	if err := auth.UpdateSettings(auth.System(access.Admin), "demo/a", true, func() error {
		return c.Update(ctx, "demo", "a", cfg)
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.Maintain(ctx, "demo", "a", cfg); !errors.Is(err, catalog.ErrConflict) {
		t.Fatal("stale settings accepted", err)
	}
	apply := func(change access.Change) {
		t.Helper()
		if _, err := auth.Apply(ctx, auth.System(access.Admin), change); err != nil {
			t.Fatalf("%s: %v", change.Op, err)
		}
	}
	apply(access.Change{Op: "create", Name: "user:alice", Password: "password"})
	apply(access.Change{Op: "create", Name: "service:ci"})
	apply(access.Change{Op: "team", Name: "team:Z"})
	apply(access.Change{Op: "team", Name: "team:a"})
	apply(access.Change{Op: "add", Team: "team:Z", Name: "user:alice"})
	apply(access.Change{Op: "grant", Subject: "team:Z", Role: "runner", Scope: "demo/a"})
	apply(access.Change{Op: "boundary", Scope: "demo/a", RunAs: "service:ci", Revision: cfg.Current})
	session, err := auth.Login(ctx, "alice", "password", false)
	if err != nil {
		t.Fatal(err)
	}
	actor, err := auth.Authenticate(ctx, session.Secret, true)
	if err != nil || !actor.Can("run", "demo/a") || actor.Can("run", "demo/b") {
		t.Fatal("wrong launch permissions", err)
	}
	state, err := auth.State(ctx)
	if err != nil || len(state.Tokens) != 1 || state.Tokens[0] != session.Token || !auth.System(access.Runner).Can("run", "demo/a") {
		t.Fatal("missing session or shared grant", err)
	}
	launch, err := c.PrepareGranted(ctx, "demo", "a", catalog.Parameters{}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	who := actor.ForLaunch(actor.Name, launch.Scope(), launch.Revision())
	if err := ledger.SubmitAs(ctx, "one", "profile", []byte("body"), "normal", launch, who, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := auth.Run(ctx, "one"); err != nil || got != who || got.RunAs != "service:ci" {
		t.Fatal(got, err)
	}
	apply(access.Change{Op: "disable", Name: actor.Name})
	if _, err := auth.Authenticate(ctx, session.Secret, true); !errors.Is(err, access.ErrDenied) {
		t.Fatal("session survived disable", err)
	}
	events, err := auth.Events(ctx, access.AuditFilter{Query: "ALICE LAUNCH"})
	if err != nil || len(events) != 1 || events[0].Result != "accepted" {
		t.Fatal(events, err)
	}
	if err := auth.Expire(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if events, err := auth.Events(ctx, access.AuditFilter{}); err != nil || len(events) != 0 {
		t.Fatal(events, err)
	}
}
