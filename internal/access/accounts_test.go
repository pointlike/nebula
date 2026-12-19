package access

import (
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"nebula/internal/pgtest"
	"nebula/internal/postgres"
)

func accountService(t *testing.T, path string) *Service {
	t.Helper()
	var db *sql.DB
	var err error
	if postgres.IsPath(path) {
		db, err = postgres.DB(path, false)
	} else {
		db, err = sql.Open("sqlite", path)
	}
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS pipelines(project TEXT, pipeline TEXT, allow_run INTEGER)`); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), db, db)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func adminChange(t *testing.T, s *Service, c Change) any {
	t.Helper()
	out, err := s.Apply(t.Context(), s.System(Admin), c)
	if err != nil {
		t.Fatalf("%s %s: %v", c.Op, c.Name, err)
	}
	return out
}

func authenticated(t *testing.T, s *Service, out Issued) Principal {
	t.Helper()
	u, err := s.Authenticate(t.Context(), out.Secret, out.Token.Session)
	if err != nil || u.Token != out.Token {
		t.Fatalf("authenticate %s: %v", out.Token.Name, err)
	}
	return u
}

func TestConcurrentSetup(t *testing.T) {
	ctx, s := t.Context(), accountService(t, ":memory:")
	before := s.Policy()
	start := time.Now()
	type result struct {
		out Issued
		err error
	}
	results := make(chan result, 2)
	for _, name := range []string{"alice", "user:bob"} {
		go func() {
			out, err := s.Setup(ctx, name, "first password", true)
			results <- result{out, err}
		}()
	}
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || !errors.Is(loser.err, ErrDenied) || loser.out != (Issued{}) {
		t.Fatalf("setup results: %v, %v", winner.err, loser.err)
	}
	u := authenticated(t, s, winner.out)
	if !before.NeedsSetup() || before.LocalAuth() || u.NeedsSetup() || !u.LocalAuth() ||
		!u.Admin() || !u.HasPassword(u.Name) || !u.Token.Session || u.Token.Label != "browser" ||
		u.Token.Expires < start.Add(12*time.Hour).UnixMicro() || u.Token.Expires > time.Now().Add(12*time.Hour).UnixMicro() {
		t.Fatal("wrong initial policy or session")
	}
	state, err := s.State(ctx)
	if err != nil || len(state.Accounts) != 1 || state.Accounts[0].Name != u.Name ||
		!slices.Equal(state.Grants, []Grant{{u.Name, "admin", "*"}}) ||
		len(state.Tokens) != 1 || state.Tokens[0] != u.Token {
		t.Fatal("unexpected setup state", state, err)
	}
	events, err := s.Events(ctx, AuditFilter{})
	if err != nil || len(events) != 3 || events[0].Action != "login" || events[1].Action != "grant" ||
		events[2].Action != "setup" || events[2].Target != u.Name {
		t.Fatal("setup audit", events, err)
	}
}

func TestSetupRollbackAndTokenMode(t *testing.T) {
	ctx, path := t.Context(), t.TempDir()+"/access.db"
	s := accountService(t, path)
	for _, name := range []string{"", "user:", "system:admin", "service:ci", "user:bad/name"} {
		if _, err := s.Setup(ctx, name, "password", true); err == nil {
			t.Fatalf("accepted setup name %q", name)
		}
	}
	if _, err := s.Setup(ctx, "alice", "", true); err == nil {
		t.Fatal("accepted empty password")
	}
	// Fail after the account, grant and credential have all been inserted.
	if _, err := s.db.Exec(`CREATE TRIGGER fail_login BEFORE INSERT ON access_audit WHEN NEW.action='login'
		BEGIN SELECT RAISE(ABORT, 'audit failed'); END`); err != nil {
		t.Fatal(err)
	}
	if out, err := s.Setup(ctx, "alice", "password", true); err == nil || out != (Issued{}) {
		t.Fatal("returned a session on audit failure", err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER fail_login`); err != nil {
		t.Fatal(err)
	}
	s = accountService(t, path)
	events, err := s.Events(ctx, AuditFilter{})
	if err != nil || len(events) != 0 || !s.Policy().NeedsSetup() || s.Policy().LocalAuth() {
		t.Fatal("partial setup", events, err)
	}
	out, err := s.Setup(ctx, "user:alice", "password", false)
	if err != nil || out.Token.Name != "user:alice" {
		t.Fatal("retry setup", err)
	}
	tokens, err := s.Tokens(ctx, "user:alice")
	if err != nil || len(tokens) != 1 || tokens[0] != out.Token {
		t.Fatal("uncommitted session survived", tokens, err)
	}
	adminChange(t, s, Change{Op: "disable", Name: out.Token.Name})
	s = accountService(t, path)
	if s.Policy().LocalAuth() || s.Policy().NeedsSetup() || s.Policy().Enabled(out.Token.Name) {
		t.Fatal("disabled account reopened setup or opted into local sign-in")
	}
}

func TestCreateWithGrant(t *testing.T) {
	ctx, path := t.Context(), t.TempDir()+"/access.db"
	s, stale := accountService(t, path), accountService(t, path)
	admin := s.System(Admin)
	c := Change{Op: "create", Name: "service:ci", Role: "runner", Scope: "app/test"}
	if _, err := s.Apply(ctx, s.System(Runner), c); !errors.Is(err, ErrDenied) {
		t.Fatal("non-admin create", err)
	}
	for _, bad := range []Change{
		{Op: "create", Name: c.Name, Role: "admin", Scope: "app"},
		{Op: "create", Name: c.Name, Role: "admin"},
		{Op: "create", Name: c.Name, Scope: "*"},
		{Op: "create", Name: c.Name, Role: "unknown", Scope: "*"},
	} {
		if _, err := s.Apply(ctx, admin, bad); err == nil || !admin.Valid() {
			t.Fatal("invalid grant affected policy", bad, err)
		}
	}
	adminChange(t, s, c)
	p := s.Policy()
	if p.NeedsSetup() || p.LocalAuth() || p.HasPassword(c.Name) || !p.Can(c.Name, "run", c.Scope) ||
		p.Can(c.Name, "run", "app/other") || p.Can(c.Name, "operate", c.Scope) {
		t.Fatal("wrong account state or grant scope")
	}
	events, err := s.Events(ctx, AuditFilter{})
	if err != nil || len(events) != 2 || events[0].Action != "grant" || events[0].Target != "service:ci runner app/test" ||
		events[1].Action != "create" || events[1].Target != c.Name {
		t.Fatal("expected only committed create and grant", events, err)
	}
	for _, service := range []*Service{s, stale} {
		if _, err := service.Setup(ctx, "alice", "password", true); !errors.Is(err, ErrDenied) {
			t.Fatal("setup despite existing service account", err)
		}
	}
}

func TestLastLocalAdmin(t *testing.T) {
	testLastLocalAdmin(t, t.TempDir()+"/access.db")
}

func TestPostgresAccounts(t *testing.T) {
	testLastLocalAdmin(t, pgtest.Path(t))
}

func testLastLocalAdmin(t *testing.T, path string) {
	ctx, s := t.Context(), accountService(t, path)
	out, err := s.Setup(ctx, "alice", "password", true)
	if err != nil {
		t.Fatal(err)
	}
	const alice, bob, team = "user:alice", "user:bob", "team:ops"
	adminChange(t, s, Change{Op: "create", Name: "service:ci", Role: "admin", Scope: "*"})
	adminChange(t, s, Change{Op: "create", Name: bob, Issuer: "issuer", Subject: alice, Role: "admin", Scope: "*"})
	reject := func(c Change) {
		t.Helper()
		u := authenticated(t, s, out)
		if _, err := s.Apply(ctx, u, c); !errors.Is(err, ErrLastAdmin) || !u.Valid() {
			t.Fatalf("last admin %s: %v", c.Op, err)
		}
	}
	disable := Change{Op: "disable", Name: alice}
	revoke := Change{Op: "revoke", Subject: alice, Role: "admin", Scope: "*"}
	reject(disable)
	reject(revoke)
	adminChange(t, s, Change{Op: "team", Name: team})
	adminChange(t, s, Change{Op: "grant", Subject: team, Role: "admin", Scope: "*"})
	adminChange(t, s, Change{Op: "add", Team: team, Name: alice})
	adminChange(t, s, revoke) // Alice's only remaining admin grant is inherited.
	reject(Change{Op: "remove", Team: team, Name: alice})
	reject(Change{Op: "revoke", Subject: team, Role: "admin", Scope: "*"})
	before := s.Policy()
	adminChange(t, s, Change{Op: "password", Name: bob, Password: "second password"})
	if before.HasPassword(bob) || !s.Policy().HasPassword(bob) || !s.Policy().Admin(bob) {
		t.Fatal("setting the first local password did not update the correct snapshot")
	}
	adminChange(t, s, disable)
	s = accountService(t, path)
	if !s.Policy().LocalAuth() || s.Policy().NeedsSetup() || s.Policy().Admin(alice) || !s.Policy().Admin(bob) {
		t.Fatal("lost local mode or replacement administrator on reopen")
	}
	if _, err := s.Authenticate(ctx, out.Secret, true); !errors.Is(err, ErrDenied) {
		t.Fatal("disabled administrator's session survived", err)
	}
}

func TestChangePassword(t *testing.T) {
	ctx, s := t.Context(), accountService(t, ":memory:")
	const name, old = "user:alice", "old password"
	adminChange(t, s, Change{Op: "create", Name: "service:ci"})
	other := adminChange(t, s, Change{Op: "issue", Name: "service:ci", TTL: "1h"}).(Issued)
	adminChange(t, s, Change{Op: "create", Name: name, Issuer: "issuer", Subject: "alice"})
	external, err := s.External(ctx, "issuer", "alice")
	if err != nil {
		t.Fatal(err)
	}
	oidc := authenticated(t, s, external)
	if oidc.HasPassword(name) || !errors.Is(s.ChangePassword(ctx, oidc, "", "new"), ErrDenied) {
		t.Fatal("passwordless account changed password")
	}
	adminChange(t, s, Change{Op: "password", Name: name, Password: old})
	browser, err := s.Login(ctx, "alice", old, false)
	if err != nil {
		t.Fatal(err)
	}
	u := authenticated(t, s, browser)
	token := adminChange(t, s, Change{Op: "issue", Name: name, Label: "browser", TTL: "1h"}).(Issued)
	for _, who := range []Principal{s.System(Admin), s.System(name), authenticated(t, s, other), authenticated(t, s, token), oidc} {
		if err := s.ChangePassword(ctx, who, old, "new"); !errors.Is(err, ErrDenied) {
			t.Fatalf("%s changed password without a valid session: %v", who.Name, err)
		}
	}
	if _, err := s.Apply(ctx, u, Change{Op: "password", Name: name, Password: "new"}); !errors.Is(err, ErrDenied) {
		t.Fatal("non-admin bypassed password verification", err)
	}
	if err := s.ChangePassword(ctx, u, "wrong", "new"); !errors.Is(err, ErrDenied) {
		t.Fatal("wrong current password", err)
	}
	if err := s.ChangePassword(ctx, u, old, ""); err == nil || !u.Valid() {
		t.Fatal("empty replacement affected session", err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fail_password BEFORE INSERT ON access_audit WHEN NEW.action='password'
		BEGIN SELECT RAISE(ABORT, 'audit failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.ChangePassword(ctx, u, old, "uncommitted"); err == nil || errors.Is(err, ErrDenied) || !u.Valid() {
		t.Fatal("failed audit did not roll back password change", err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER fail_password`); err != nil {
		t.Fatal(err)
	}
	authenticated(t, s, browser)
	authenticated(t, s, token)
	second, err := s.External(ctx, "issuer", "alice")
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for _, session := range []Principal{u, authenticated(t, s, second)} {
		go func() { results <- s.ChangePassword(ctx, session, old, "new password") }()
	}
	first, last := <-results, <-results
	if first != nil {
		first, last = last, first
	}
	if first != nil || !errors.Is(last, ErrDenied) || u.Valid() {
		t.Fatalf("competing password changes: %v, %v", first, last)
	}
	for _, out := range []Issued{browser, second, token} {
		if _, err := s.Authenticate(ctx, out.Secret, out.Token.Session); !errors.Is(err, ErrDenied) {
			t.Fatal("credential survived password change", err)
		}
	}
	authenticated(t, s, other)
	if _, err := s.Login(ctx, name, old, false); !errors.Is(err, ErrDenied) {
		t.Fatal("old password still valid", err)
	}
	if _, err := s.Login(ctx, name, "new password", false); err != nil {
		t.Fatal("new password did not work", err)
	}
	events, err := s.Events(ctx, AuditFilter{Query: "user:alice password"})
	if err != nil || len(events) != 1 || events[0].Target != name || events[0].Result != "ok" {
		t.Fatal("self-service audit", events, err)
	}
}
