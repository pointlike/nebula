package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nebula/internal/access"
	"nebula/internal/admin"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/fleet"
	"nebula/internal/history"
	"nebula/internal/pgtest"
	"nebula/internal/scheduler"
)

func TestAgentEnrollmentCLI(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	ctx, base := startChildServer(t, filepath.Join(dir, "runs.db"))
	query := coordinatorQuery(t, ctx, base)
	adminRequest := func(route, body string, status int) string {
		t.Helper()
		return query("test-admin", "/api/admin"+route, body, status)
	}
	const invite = "/agents/enroll"
	const body = `{"id":"builder","pool":"ci"}`
	query("bad", "/api/admin"+invite, body, 401)
	adminRequest(invite, body, 409) // nonexistent pool
	adminRequest("", `{"version":1,"config":{"pools":{"ci":{"maxAgents":1},"release":{}}}}`, 200)
	adminRequest(invite, `{"id":"local","pool":"ci"}`, 400)
	adminRequest(invite, `{"id":"builder","pool":"ci","ttl":"24h"}`, 400)
	var e enrollment
	if err := json.Unmarshal([]byte(adminRequest(invite, body, 200)), &e); err != nil || e.Token == "" || e.Expires <= time.Now().UnixMicro() {
		t.Fatal("expected a short-lived enrollment token")
	}
	t.Setenv("WORKER_INVITE", e.Token)
	cmd := []string{"agent", "enroll", "--server", base, "--name", "builder", "--token-env", "WORKER_INVITE"}
	var stdout, stderr bytes.Buffer
	if err := run(ctx, cmd, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(defaultAgentDir, agentKeyFile)
	if info, err := os.Stat(file); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("expected a private credential file")
	}
	creds, err := loadAgentCredentials(defaultAgentDir, base, "builder")
	if err != nil || creds.Key == "" || creds.Key == e.Token {
		t.Fatal("expected an independent, durable credential")
	}
	if err := run(ctx, cmd, &stdout, &stderr); err == nil {
		t.Fatal("replayed enrollment token")
	}
	t.Setenv("WORKER_INVITE", "")
	t.Setenv("NEBULA_AGENT_TOKEN", "stale-shared-key")
	for _, args := range [][]string{
		{"agent", "--connect", base, "--name", "other"},
		{"agent", "--connect", base + "/other", "--name", "builder"},
	} {
		if err := run(ctx, args, &stdout, &stderr); err == nil || !strings.Contains(err.Error(), "different coordinator or name") {
			t.Fatalf("misbound credentials: %v", err)
		}
	}
	registry := adminRequest("/agents", "", 200)
	if !strings.Contains(registry, `"source":"enrolled"`) || !strings.Contains(registry, `"source":"local"`) {
		t.Fatal("incomplete agent inventory")
	}
	output := stdout.String() + stderr.String() + registry + query("test-admin", "/api/audit", "", 200)
	for _, secret := range []string{e.Token, creds.Key, agentHash(e.Token), agentHash(creds.Key)} {
		if strings.Contains(output, secret) {
			t.Fatal("credential material escaped into output or audit")
		}
	}

	worker, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	log := notices{make(chan string, 64)}
	go func() {
		done <- run(worker, []string{"agent", "--connect", base, "--name", "builder"}, io.Discard, log)
	}()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	wait := func(pool string, draining bool) {
		t.Helper()
		fleetAwait(t, ctx, "builder in "+pool, func() error {
			var v fleet.View
			if err := json.Unmarshal([]byte(query("test-admin", "/api/fleet", "", 200)), &v); err != nil {
				return err
			}
			for _, a := range v.Agents {
				if a.ID == "builder" && a.Connected && a.Healthy && a.Pool == pool && a.Draining == draining {
					return nil
				}
			}
			return errors.New("builder has not reached the expected state")
		})
	}
	log.expect(t, "Agent builder connected")
	wait("ci", false)
	adminRequest(invite, `{"id":"overflow","pool":"ci"}`, 409)
	adminRequest("/agents", `{"action":"move","id":"builder","version":1,"pool":"release"}`, 409)
	adminRequest("/agents", `{"action":"disable","id":"builder","version":1}`, 200)
	wait("ci", true)
	adminRequest("/agents", `{"action":"enable","id":"builder","version":1}`, 409)
	adminRequest("/agents", `{"action":"enable","id":"builder","version":2}`, 200)
	wait("ci", false)
	query("test-admin", "/api/control", `{"action":"drain","id":"builder"}`, 200)
	adminRequest("/agents", `{"action":"move","id":"builder","version":3,"pool":"release"}`, 200)
	log.expect(t, "Agent builder connected")
	wait("release", true)
	query("test-admin", "/api/control", `{"action":"undrain","id":"builder"}`, 200)
	wait("release", false)
}

func TestAgentEnrollmentRejectsRedirect(t *testing.T) {
	var seen atomic.Bool
	token := agentSecret(enrollmentPrefix)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("followed credential redirect")
	}))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+token {
			seen.Store(true)
		}
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	t.Setenv("INVITE", token)
	err := enrollCommand(t.Context(), []string{"--name", "a", "--server", srv.URL, "--dir", t.TempDir(), "--token-env", "INVITE"}, io.Discard, io.Discard)
	if !seen.Load() || err == nil || strings.Contains(err.Error(), token) {
		t.Fatal("expected a sanitized redirect error")
	}
}

func TestAgentRegistrationPersistence(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { registrationPersistence(t, filepath.Join(t.TempDir(), "runs.db")) })
	t.Run("postgres", func(t *testing.T) { registrationPersistence(t, pgtest.Path(t)) })
}

func registrationPersistence(t *testing.T, path string) {
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	t.Setenv("NEBULA_TOKEN", "root")
	t.Setenv("NEBULA_RUN_TOKEN", "runner")
	t.Setenv("NEBULA_AGENT_TOKEN", "shared")
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg, err := config("")
	if err != nil {
		t.Fatal(err)
	}
	open := func() *coordinator {
		t.Helper()
		ledger, err := cluster.OpenLedger(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ledger.Close() })
		s := scheduler.New(scheduler.Config{})
		c := &coordinator{cfg: cfg, ctx: ctx, scheduler: s, ledger: ledger, hub: cluster.NewHub(s, ledger, store), tokenAuth: true}
		if err := c.openManagement(ctx); err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := open()
	root := c.ledger.Access.System(access.Admin)
	if _, err := c.issueEnrollment(ctx, c.ledger.Access.System(access.Runner), "a", "general", time.Minute); !errors.Is(err, access.ErrDenied) {
		t.Fatal("non-admin could issue tokens")
	}
	issue := func(id string) enrollment {
		t.Helper()
		e, err := c.issueEnrollment(ctx, root, id, "general", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	stale := issue("a")
	e := issue("a")
	expired := issue("old")
	db := c.ledger.AdminDB()
	if _, err := db.ExecContext(ctx, `UPDATE agent_enrollments SET expires=0 WHERE id='old'`); err != nil {
		t.Fatal(err)
	}
	var hash string
	if err := db.QueryRowContext(ctx, `SELECT token_hash FROM agent_enrollments WHERE id='a'`).Scan(&hash); err != nil || hash != agentHash(e.Token) {
		t.Fatal("invitation was not hashed")
	}
	if err := c.ledger.Close(); err != nil {
		t.Fatal(err)
	}
	c = open()
	root = c.ledger.Access.System(access.Admin)
	key := agentSecret(agentKeyPrefix)
	req := enrollmentRequest{ID: "a", Pool: "general", KeyHash: agentHash(key)}
	for _, invalid := range []struct {
		token string
		req   enrollmentRequest
	}{
		{stale.Token, req},
		{expired.Token, enrollmentRequest{"old", "general", req.KeyHash}},
		{e.Token, enrollmentRequest{"other", req.Pool, req.KeyHash}},
		{e.Token, enrollmentRequest{req.ID, "other", req.KeyHash}},
		{e.Token, enrollmentRequest{req.ID, req.Pool, agentHash("shared")}},
		{e.Token, enrollmentRequest{req.ID, req.Pool, agentHash("root")}},
	} {
		if _, err := c.registerAgent(ctx, invalid.token, invalid.req); !errors.Is(err, errInvalidEnrollment) {
			t.Fatalf("invalid enrollment: %v", err)
		}
	}
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := c.registerAgent(ctx, e.Token, req)
			results <- err
		}()
	}
	a, b := <-results, <-results
	if (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), errInvalidEnrollment) {
		t.Fatalf("concurrent redemption: %v, %v", a, b)
	}
	if err := c.ledger.AdminReader().QueryRowContext(ctx, `SELECT credential_hash FROM agent_registrations WHERE id='a'`).Scan(&hash); err != nil || hash != req.KeyHash {
		t.Fatal("worker credential was not hashed")
	}
	auth := func(id, key string, want bool) {
		t.Helper()
		if pool, ok := c.authenticateAgent(id, key); ok != want || ok && pool != "general" {
			t.Errorf("authentication result for %q: %t, want %t", id, ok, want)
		}
	}
	auth("local", "shared", false)
	auth("other", "shared", true)
	auth("a", "shared", false)
	auth("a", e.Token, false)
	auth("a", key, true)
	if err := c.changeRegistration(ctx, root, agentChange{ID: "a", Version: 1, Action: "disable"}); err != nil {
		t.Fatal(err)
	}
	if err := c.ledger.Close(); err != nil {
		t.Fatal(err)
	}
	c = open()
	root = c.ledger.Access.System(access.Admin)
	auth("a", "shared", false)
	auth("a", key, false)
	if _, ok := c.authenticateWorker("a", key, true); !ok {
		t.Fatal("disabled worker cannot finish an authorized artifact transfer")
	}
	if err := c.changeRegistration(ctx, root, agentChange{ID: "a", Version: 2, Action: "enable"}); err != nil {
		t.Fatal(err)
	}
	auth("a", key, true)
	revoke := agentChange{ID: "a", Version: 3, Action: "revoke"}
	if err := c.changeRegistration(ctx, root, revoke); !errors.Is(err, admin.ErrConflict) {
		t.Fatal("revocation must require disable first")
	}
	if err := c.changeRegistration(ctx, root, agentChange{ID: "a", Version: 3, Action: "disable"}); err != nil {
		t.Fatal(err)
	}
	revoke.Version = 4
	if err := c.changeRegistration(ctx, root, revoke); err != nil {
		t.Fatal(err)
	}
	if err := c.ledger.Close(); err != nil {
		t.Fatal(err)
	}
	c = open()
	root = c.ledger.Access.System(access.Admin)
	auth("a", "shared", false)
	auth("a", key, false)
	if _, ok := c.authenticateWorker("a", key, true); ok {
		t.Fatal("revoked credential allowed for transfers")
	}
	replacement := issue("a")
	if _, err := c.registerAgent(ctx, replacement.Token, req); !errors.Is(err, errInvalidEnrollment) {
		t.Fatal("revoked credential reused")
	}
	newKey := agentSecret(agentKeyPrefix)
	req.KeyHash = agentHash(newKey)
	if _, err := c.registerAgent(ctx, replacement.Token, req); err != nil {
		t.Fatal(err)
	}
	auth("a", newKey, true)
	auth("a", key, false)
	if _, err := c.registerAgent(ctx, issue("other").Token, enrollmentRequest{"other", req.Pool, agentHash(key)}); !errors.Is(err, errInvalidEnrollment) {
		t.Fatal("replacement allowed reuse of a permanently revoked key")
	}
	if err := c.changeRegistration(ctx, root, agentChange{ID: "a", Version: 1, Action: "disable"}); !errors.Is(err, admin.ErrConflict) {
		t.Fatal("stale edit applied to the new enrollment")
	}
	c.cfg.Agents = map[string]agentGrant{"a": {Pool: "general", TokenEnv: "NEBULA_AGENT_TOKEN"}}
	if err := c.initRegistrations(ctx); err == nil {
		t.Fatal("startup allowed a configured identity to shadow an enrollment")
	}
}

func TestAgentPoolAccessFence(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	t.Setenv("NEBULA_TOKEN", "root")
	t.Setenv("NEBULA_AGENT_TOKEN", "")
	t.Setenv("NAMED_TOKEN", "worker")
	path := filepath.Join(t.TempDir(), "runs.db")
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	cfg, err := config("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agents = map[string]agentGrant{"old": {Pool: "build", TokenEnv: "NAMED_TOKEN"}}
	s := scheduler.New(scheduler.Config{})
	c := &coordinator{cfg: cfg, ctx: ctx, scheduler: s, ledger: ledger, hub: cluster.NewHub(s, ledger, store), tokenAuth: true}
	if err := c.openManagement(ctx); err != nil {
		t.Fatal(err)
	}
	root := ledger.Access.System(access.Admin)
	if _, err := c.issueEnrollment(ctx, root, "old", "build", time.Minute); !errors.Is(err, admin.ErrConflict) {
		t.Fatal("enrollment shadowed a configured worker")
	}
	if _, ok := c.authenticateAgent("old", "worker"); !ok {
		t.Fatal("lost original worker")
	}
	apply := func(req admin.Config) error {
		t.Helper()
		plan, err := c.planConfiguration(ctx, root, admin.Request{Config: req})
		if err == nil {
			_, err = c.applyConfiguration(ctx, root, plan)
		}
		return err
	}
	if err := apply(admin.Config{Pools: map[string]admin.Pool{"build": {MaxAgents: 2}}}); err != nil {
		t.Fatal(err)
	}
	invite := func(id string) enrollment {
		t.Helper()
		e, err := c.issueEnrollment(ctx, root, id, "build", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	first, second := invite("new"), invite("overflow")
	register := func(id, token string) error {
		_, err := c.registerAgent(ctx, token, enrollmentRequest{ID: id, KeyHash: agentHash(agentSecret(agentKeyPrefix))})
		return err
	}
	if err := register("new", first.Token); err != nil {
		t.Fatal(err)
	}
	if err := register("overflow", second.Token); !errors.Is(err, admin.ErrConflict) {
		t.Fatalf("racing invitation bypassed membership cap: %v", err)
	}
	for _, invalid := range []admin.Pool{{Archived: true}, {MaxAgents: 1}} {
		if err := apply(admin.Config{Pools: map[string]admin.Pool{"build": invalid}}); !errors.Is(err, admin.ErrConflict) {
			t.Fatalf("accepted invalid membership: %v", err)
		}
	}

	who := root.ForLaunch(access.Admin, "app/test", "rev")
	c.live = map[string]*running{"run": {who: who}}
	if err := s.BeginScoped("run", scheduler.Policy{}, c.agentScope(root.Policy, who)); err != nil {
		t.Fatal(err)
	}
	defer s.End("run")
	session, err := s.Open(ctx, "run", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	// A policy edit must also revoke an administrator's waiting ticket.
	ticket := scheduler.Request{Invocation: 1, Handler: "exec"}
	ticket.Options.Requires.Pool = "general"
	if err := session.Submit([]scheduler.Request{ticket}); err != nil {
		t.Fatal(err)
	}
	if err := apply(admin.Config{Projects: map[string]admin.Project{"app": {AllowedPools: []string{"build"}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Take(); !errors.Is(err, scheduler.ErrAccess) {
		t.Fatalf("stale live placement escaped project edit: %v", err)
	}
	scope := c.agentScope(root.Policy, who)
	if scope == nil || len(scope.Agents) != 2 || scope.Agents["new"] != "build" || scope.Agents["old"] != "build" {
		t.Fatal("project policy did not narrow administrator placement")
	}
	// A lease taken before the edit must also fail the durable fence.
	h := &authorizedHistory{c: c, who: who, History: store}
	event := engine.Event{Kind: engine.Authorized, Authorizations: []engine.Authorization{{Invocation: 1, Number: 1, Agent: "local"}}}
	if err := h.Append(ctx, "run", 0, event); !errors.Is(err, scheduler.ErrAccess) {
		t.Fatalf("durable fence returned %v", err)
	}
	edit := func(change access.Change) {
		t.Helper()
		if _, err := ledger.Access.Apply(ctx, ledger.Access.System(access.Admin), change); err != nil {
			t.Fatal(err)
		}
	}
	const ci = "service:ci"
	edit(access.Change{Op: "create", Name: ci})
	edit(access.Change{Op: "grant", Subject: ci, Role: "runner", Scope: "app"})
	edit(access.Change{Op: "grant", Subject: ci, Role: "use", Scope: "pool:general"})
	ciRun := ledger.Access.Policy().ForLaunch(ci, "app/test", "rev")
	if got := c.agentScope(ledger.Access.Policy(), ciRun); got == nil || len(got.Agents) != 0 {
		t.Fatal("project allowed list expanded a service's execution grants")
	}
	edit(access.Change{Op: "grant", Subject: ci, Role: "use", Scope: "agent:new"})
	if got := c.agentScope(ledger.Access.Policy(), ciRun); got == nil || len(got.Agents) != 1 || got.Agents["new"] != "build" {
		t.Fatal("narrow individual grant did not apply to enrolled agent")
	}
	if err := c.changeRegistration(ctx, root, agentChange{ID: "new", Action: "disable", Version: 1}); !errors.Is(err, access.ErrDenied) {
		t.Fatalf("stale admin credentials accepted: %v", err)
	}
}
