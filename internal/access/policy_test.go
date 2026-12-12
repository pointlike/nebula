package access

import (
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

type policyFixture struct {
	*Policy
	t        *testing.T
	db       *sql.DB
	accounts map[string]bool
}

func newPolicyFixture(t *testing.T) *policyFixture {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(PolicySchema); err != nil {
		t.Fatal(err)
	}
	f := &policyFixture{t: t, db: db, accounts: map[string]bool{
		"user:alice": true, "user:bob": false, "service:ci": true, "service:old": false,
	}}
	f.reload()
	return f
}

func (f *policyFixture) begin() *sql.Tx {
	f.t.Helper()
	tx, err := f.db.Begin()
	if err != nil {
		f.t.Fatal(err)
	}
	return tx
}

func (f *policyFixture) reload() {
	f.t.Helper()
	tx := f.begin()
	defer tx.Rollback()
	p, err := LoadPolicy(f.t.Context(), tx, f.accounts)
	if err != nil {
		f.t.Fatal(err)
	}
	f.Policy = p
}

func (f *policyFixture) edit(op string, value any) {
	f.t.Helper()
	tx := f.begin()
	defer tx.Rollback()
	g, _ := value.(Grant)
	m, _ := value.(Member)
	b, _ := value.(Boundary)
	if err := f.Change(f.t.Context(), tx, op, g, m, b); err != nil {
		f.t.Fatalf("%s %+v: %v", op, value, err)
	}
	p, err := LoadPolicy(f.t.Context(), tx, f.accounts)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
	f.Policy = p
}

func TestPolicyTeamAndDirectGrants(t *testing.T) {
	f := newPolicyFixture(t)
	const alice = "user:alice"
	m := Member{"team:eng", alice}
	f.edit("team", Member{Team: m.Team})
	f.edit("add", m)
	f.edit("add", Member{m.Team, "user:bob"})
	f.edit("add", Member{m.Team, "service:ci"})
	inherited := Grant{m.Team, "operator", "core"}
	direct := Grant{alice, "logs", "core/build"}
	f.edit("grant", inherited)
	f.edit("grant", direct)
	teams, grants := f.Effective(alice)
	if !slices.Equal(teams, []string{m.Team}) || !slices.Equal(grants, []Grant{inherited, direct}) {
		t.Fatalf("effective teams/grants: %v %v", teams, grants)
	}
	teams[0], grants[0].Role = "", "admin"
	if !f.Can(alice, "operate", "core/build") || !f.Can(alice, "logs", "core/build") ||
		f.Can(alice, "logs", "core") || f.Can(alice, "logs", "core/test") || f.Admin(alice) {
		t.Fatal("direct and inherited permissions did not compose at the correct scopes")
	}
	if !f.Can("service:ci", "run", "core/build") || f.Can("user:bob", "view", "core") {
		t.Fatal("expected team rights for the enabled service only")
	}

	original := f.Policy
	f.accounts[alice] = false
	f.reload()
	if !original.Enabled(alice) || f.Enabled(alice) || f.Can(alice, "run", "core/build") {
		t.Fatal("account state leaked between snapshots")
	}
	f.accounts[alice] = true
	f.reload()
	f.edit("remove", m)
	if f.Can(alice, "run", "core/build") || !f.Can(alice, "logs", "core/build") {
		t.Fatal("removing a member should drop only inherited grants")
	}
	f.edit("revoke", direct)
	f.reload()
	if f.Can(alice, "view", "core/build") || !f.Can("service:ci", "run", "core/build") {
		t.Fatal("wrong grants after reloading committed changes")
	}
}

func TestPolicyCatalogRoles(t *testing.T) {
	f := newPolicyFixture(t)
	const alice = "user:alice"
	actions := []string{"view", "run", "operate", "maintain", "logs", "previews", "artifacts", "signal", "publish"}
	for role, want := range map[string][]string{
		"viewer": actions[:1], "runner": actions[:2], "operator": actions[:3], "maintainer": actions[:4],
		"logs": {"view", "logs"}, "previews": {"view", "previews"}, "artifacts": {"view", "artifacts"},
		"signal": {"view", "signal"}, "publish": {"view", "publish"},
	} {
		f.edit("grant", Grant{alice, role, role})
		for _, action := range actions {
			if f.Can(alice, action, role+"/build") != slices.Contains(want, action) {
				t.Errorf("unexpected %s permission for %s", action, role)
			}
		}
	}
	f.edit("grant", Grant{alice, "runner", "app/z"})
	f.edit("grant", Grant{alice, "logs", "app/z"})
	f.edit("grant", Grant{alice, "viewer", "app/a"})
	f.edit("grant", Grant{alice, "use", "pool:general"})
	projects, pipelines := f.Visible(alice)
	if !slices.Equal(projects, []string{"artifacts", "logs", "maintainer", "operator", "previews", "publish", "runner", "signal", "viewer"}) ||
		!slices.Equal(pipelines, []string{"app/a", "app/z"}) || f.Can(alice, "view", "app") || f.Can(alice, "run", "app/a") {
		t.Fatalf("incorrect visibility: %v %v", projects, pipelines)
	}
	f.edit("grant", Grant{alice, "viewer", "*"})
	projects, pipelines = f.Visible(alice)
	if !slices.Equal(projects, []string{"*"}) || len(pipelines) != 0 || !f.Can(alice, "view", "other/ci") ||
		!f.Can(alice, "run", "app/z") || f.Can(alice, "view", "agent:ci") || f.Can(alice, "view", "app/../ci") {
		t.Fatal("wildcard should cover only catalog scopes and preserve narrower grants")
	}
}

func TestPolicySystemAndAgentRoles(t *testing.T) {
	f := newPolicyFixture(t)
	const runner, auto, alice = "system:runner", "system:automation", "user:alice"
	if !f.Can(runner, "view", "p") || !f.Can(runner, "logs", "p/q") || !f.Can(runner, "previews", "p/q") ||
		f.Can(runner, "run", "p/q") || f.Can(runner, "artifacts", "p/q") || f.Admin(runner) ||
		!f.Agent(runner, "use", "a", "general") || f.Agent(runner, "use", "a", "gpu") {
		t.Fatal("incorrect built-in runner permissions")
	}
	f.edit("grant", Grant{auto, "use", "agent:a"})
	if f.Admin(auto) || f.Can(auto, "view", "*") || !f.Agent(auto, "use", "a", "gpu") || f.Agent(auto, "use", "b", "gpu") {
		t.Fatal("automation must be limited to explicit execution grants")
	}
	f.edit("grant", Grant{alice, "manage", "agent:a"})
	f.edit("grant", Grant{alice, "use", "pool:gpu"})
	f.edit("grant", Grant{alice, "view", "pool:general"})
	if !f.Agent(alice, "view", "a", "other") || !f.Agent(alice, "manage", "a", "general") ||
		f.Agent(alice, "use", "a", "general") || !f.Agent(alice, "use", "a", "gpu") ||
		!f.Agent(alice, "view", "b", "gpu") || f.Agent(alice, "manage", "b", "gpu") || f.Can(alice, "view", "*") {
		t.Fatal("agent and pool grants must compose without implying catalog access or use from manage")
	}
	f.edit("team", Member{Team: "team:ops"})
	f.edit("add", Member{"team:ops", alice})
	f.edit("grant", Grant{"team:ops", "admin", "*"})
	for _, name := range []string{"system:admin", alice} {
		if !f.Admin(name) || !f.Can(name, "publish", "p") || !f.Agent(name, "manage", "b", "gpu") ||
			f.Can(name, "typo", "p") || f.Agent(name, "typo", "b", "gpu") {
			t.Errorf("unexpected admin permissions for %s", name)
		}
	}
}

func TestPolicyPlacementAndBinding(t *testing.T) {
	f := newPolicyFixture(t)
	const ci = "service:ci"
	b := Boundary{Scope: "app/deploy", Pools: []string{"private", "gpu"}, Agents: []string{"b", "a"},
		RunAs: ci, Revision: strings.Repeat("a0", 32)}
	f.edit("grant", Grant{ci, "use", "pool:gpu"})
	f.edit("boundary", Boundary{Scope: "app", Pools: []string{"general", "gpu"}, Agents: []string{"a", "c"}})
	f.edit("boundary", b)
	for _, name := range []string{ci, "system:admin"} {
		if !f.Allowed(name, b.Scope, "a", "gpu") || f.Allowed(name, b.Scope, "b", "gpu") ||
			f.Allowed(name, b.Scope, "c", "gpu") || f.Allowed(name, b.Scope, "a", "private") ||
			f.Allowed(name, b.Scope, "a", "general") || !f.Allowed(name, "app/test", "c", "gpu") {
			t.Errorf("project and pipeline boundaries did not intersect for %s", name)
		}
	}
	if f.Allowed("user:alice", b.Scope, "a", "gpu") || f.Binding("app/test").Scope != "" {
		t.Fatal("a boundary must not grant use or supply a sibling's binding")
	}
	got := f.Binding(b.Scope)
	if got.RunAs != ci || got.Revision != b.Revision || !slices.Equal(got.Agents, b.Agents) || !slices.Equal(got.Pools, b.Pools) {
		t.Fatalf("binding did not round-trip: %+v", got)
	}
	got.Agents[1] = "c"
	if !f.Allowed(ci, b.Scope, "a", "gpu") || f.Binding(b.Scope).Agents[1] != "a" {
		t.Fatal("binding result mutated placement policy")
	}
	if n := testing.AllocsPerRun(100, func() {
		if !f.Allowed(ci, b.Scope, "a", "gpu") || !f.Can("system:runner", "logs", b.Scope) {
			t.Fatal("read-only checks changed result")
		}
	}); n != 0 {
		t.Errorf("hot placement/catalog checks allocated %v times", n)
	}
	f.accounts[ci] = false
	f.reload()
	if f.Binding(b.Scope).RunAs != ci || f.Allowed(ci, b.Scope, "a", "gpu") {
		t.Fatal("disabled service should retain its pin but lose execution access")
	}
	f.edit("boundary", Boundary{Scope: b.Scope})
	if f.Binding(b.Scope).RunAs != "" || !f.Allowed("system:admin", b.Scope, "c", "general") ||
		f.Allowed("system:admin", b.Scope, "b", "general") {
		t.Fatal("replacing a boundary must clear omitted fields and respect project restrictions")
	}
	f.edit("clear-boundary", Boundary{Scope: "app"})
	if !f.Allowed("system:admin", b.Scope, "b", "general") || len(f.Boundaries) != 1 {
		t.Fatal("clear-boundary removed the wrong scope")
	}
}

func TestPolicyInvalidEdits(t *testing.T) {
	f := newPolicyFixture(t)
	f.edit("team", Member{Team: "team:eng"})
	ctx, tx := t.Context(), f.begin()
	defer tx.Rollback()
	for _, team := range []string{"eng", "user:alice", "team:", "team:a/b", "team:å", "team:" + strings.Repeat("a", 65)} {
		if err := f.Change(ctx, tx, "team", Grant{}, Member{Team: team}, Boundary{}); err == nil {
			t.Errorf("accepted team %q", team)
		}
	}
	for _, name := range []string{"team:eng", "system:automation", "system:admin", "system:runner", "user:unknown"} {
		if err := f.Change(ctx, tx, "add", Grant{}, Member{"team:eng", name}, Boundary{}); err == nil {
			t.Errorf("accepted team member %q", name)
		}
	}
	const user = "user:alice"
	for _, g := range []Grant{
		{"system:runner", "runner", "*"}, {"system:admin", "admin", "*"}, {"system:automation", "admin", "*"},
		{"system:automation", "view", "pool:gpu"}, {"system:automation", "use", "*"},
		{"team:missing", "viewer", "*"}, {"user:missing", "runner", "app"}, {user, "admin", "app"},
		{user, "runner", "a/b/c"}, {user, "viewer", "*/ci"}, {user, "viewer", "a/*"}, {user, "runner", "p/"},
		{user, "runner", "pool:gpu"}, {user, "use", "project"}, {user, "use", "agent:*"},
		{user, "manage", "pool:"}, {user, "view", "app"}, {user, "use", "service:ci"},
	} {
		if err := f.Change(ctx, tx, "grant", g, Member{}, Boundary{}); err == nil {
			t.Errorf("accepted grant %+v", g)
		}
	}
	rev := strings.Repeat("b", 64)
	for _, b := range []Boundary{
		{Scope: "*"}, {Scope: "app", Agents: []string{"*"}}, {Scope: "app", Pools: []string{""}},
		{Scope: "app", RunAs: "service:ci", Revision: rev}, {Scope: "app/p", RunAs: user, Revision: rev},
		{Scope: "app/p", RunAs: "service:old", Revision: rev}, {Scope: "app/p", RunAs: "service:missing", Revision: rev},
		{Scope: "app/p", Revision: rev}, {Scope: "app/p", RunAs: "service:ci", Revision: rev[:63]},
		{Scope: "app/p", RunAs: "service:ci", Revision: strings.ToUpper(rev)},
	} {
		if err := f.Change(ctx, tx, "boundary", Grant{}, Member{}, b); err == nil {
			t.Errorf("accepted boundary %+v", b)
		}
	}
	if err := f.Change(ctx, tx, "account", Grant{}, Member{}, Boundary{}); err == nil {
		t.Error("accepted account operation")
	}
	p, err := LoadPolicy(ctx, tx, f.accounts)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(p)
	if err != nil || string(data) != `{"teams":["team:eng"],"members":[],"grants":[],"boundaries":[]}` {
		t.Fatalf("invalid edits affected policy: %s (%v)", data, err)
	}
}

func TestPolicyRejectsInvalidStoredRules(t *testing.T) {
	f := newPolicyFixture(t)
	tx := f.begin()
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO access_grants(subject,role,scope) VALUES('system:automation','admin','*')`); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPolicy(t.Context(), tx, f.accounts); err == nil {
		t.Fatal("reserved subject bypassed validation on load")
	}
}
