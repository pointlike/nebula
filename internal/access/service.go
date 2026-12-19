// Package access owns coordinator identity, grants, audit and execution attribution.
package access

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nebula/internal/identity"
	"nebula/internal/postgres"
)

var (
	ErrDenied    = errors.New("access denied")
	ErrLastAdmin = errors.New("local sign-in requires at least one enabled administrator with a password")
)

// The coordinator is the sole ACL writer. A read fence spans admission or
// an authorization commit, never a worker's execution or a network roundtrip.
type Service struct {
	db      *sql.DB
	readers *sql.DB
	gate    sync.RWMutex
	current atomic.Pointer[version]

	// Set at startup. Check ownership under the same fence as adoption.
	GrantOwner func(Grant) string
}

type version struct{ *Policy }

func Open(ctx context.Context, db, readers *sql.DB) (*Service, error) {
	schema := identity.Schema + PolicySchema + auditSchema
	if postgres.IsDB(db) {
		schema = postgres.DDL(schema)
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	v, err := load(ctx, tx)
	if err != nil {
		return nil, err
	}
	s := &Service{db: db, readers: readers}
	s.current.Store(v)
	return s, nil
}

func load(ctx context.Context, tx *sql.Tx) (*version, error) {
	list, err := identity.Accounts(ctx, tx)
	if err != nil {
		return nil, err
	}
	enabled := make(map[string]bool, len(list))
	passwords := make(map[string]bool)
	for _, a := range list {
		enabled[a.Name] = !a.Disabled
		if a.HasPassword {
			passwords[a.Name] = true
		}
	}
	p, err := LoadPolicy(ctx, tx, enabled)
	if err != nil {
		return nil, err
	}
	p.passwords = passwords
	p.shared = make(map[string]bool)
	err = policyRows(ctx, tx, `SELECT project||'/'||pipeline FROM pipelines WHERE allow_run=1`, func(rows *sql.Rows) error {
		var scope string
		if err := rows.Scan(&scope); err != nil {
			return err
		}
		p.shared[scope] = true
		return nil
	})
	return &version{p}, err
}

func (s *Service) Policy() *Policy { return s.current.Load().Policy }
func (s *Service) Fence() (*Policy, func()) {
	s.gate.RLock()
	return s.Policy(), s.gate.RUnlock
}

// UpdateSettings fences the shared runner switch like any other launch grant.
// The catalog owns its durable value and optimistic version check.
func (s *Service) UpdateSettings(u Principal, scope string, allow bool, update func() error) error {
	s.gate.Lock()
	defer s.gate.Unlock()
	if !u.Valid() || !u.Admin() {
		return ErrDenied
	}
	if err := update(); err != nil {
		return err
	}
	if u.shared[scope] != allow {
		p := *u.Policy
		p.shared = maps.Clone(p.shared)
		if allow {
			p.shared[scope] = true
		} else {
			delete(p.shared, scope)
		}
		s.current.Store(&version{&p})
	}
	return nil
}

type State struct {
	Accounts   []identity.Account `json:"accounts"`
	Teams      []string           `json:"teams"`
	Members    []Member           `json:"members"`
	Grants     []Grant            `json:"grants"`
	Boundaries []Boundary         `json:"boundaries"`
	Tokens     []identity.Token   `json:"tokens"`
}

func (s *Service) State(ctx context.Context) (State, error) {
	p, release := s.Fence()
	defer release()
	tx, err := s.readers.BeginTx(ctx, nil)
	if err != nil {
		return State{}, err
	}
	defer tx.Rollback()
	v := State{Teams: p.Teams, Members: p.Members, Grants: p.Grants, Boundaries: p.Boundaries}
	v.Accounts, err = identity.Accounts(ctx, tx)
	if err == nil {
		v.Tokens, err = identity.Tokens(ctx, tx, "")
	}
	return v, err
}

func (s *Service) Tokens(ctx context.Context, name string) ([]identity.Token, error) {
	if name == "" {
		return nil, ErrDenied
	}
	tx, err := s.readers.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return identity.Tokens(ctx, tx, name)
}

type Change struct {
	Op       string   `json:"op"`
	Name     string   `json:"name"`
	Password string   `json:"password"`
	Issuer   string   `json:"issuer"`
	Subject  string   `json:"subject"`
	Team     string   `json:"team"`
	Role     string   `json:"role"`
	Scope    string   `json:"scope"`
	Pools    []string `json:"pools"`
	Agents   []string `json:"agents"`
	RunAs    string   `json:"runAs"`
	Revision string   `json:"revision"`
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	TTL      string   `json:"ttl"`
}

type Issued struct {
	Token  identity.Token `json:"token"`
	Secret string         `json:"secret"`
}

// Policy writes, their audit record and revision pins share one transaction.
// Publish the new immutable snapshot only after commit.
func (s *Service) Apply(ctx context.Context, u Principal, c Change) (any, error) {
	if u.service != s || !u.Valid() || !u.Admin() && c.Op != "issue" && c.Op != "revoke-token" {
		return nil, ErrDenied
	}
	return s.apply(ctx, u, c)
}

// The caller authorizes the operation. Recheck the principal under the gate
// after any password verification and hashing.
func (s *Service) apply(ctx context.Context, u Principal, c Change) (any, error) {
	var password identity.PasswordHash
	if c.Op == "password" || c.Op == "create" && c.Password != "" {
		var err error
		password, err = identity.Hash(c.Password)
		if err != nil {
			return nil, err
		}
	}
	s.gate.Lock()
	defer s.gate.Unlock()
	if !u.Valid() {
		return nil, ErrDenied
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	target := c.Name
	var response any = true
	switch c.Op {
	case "create":
		err = createAccount(ctx, tx, u.Name, c, password)
	case "password":
		err = identity.Password(ctx, tx, c.Name, password)
	case "disable", "enable":
		err = identity.Disable(ctx, tx, c.Name, c.Op == "disable")
	case "issue":
		if target == "" {
			target = u.Name
		}
		if target != u.Name && !u.Admin() {
			return nil, ErrDenied
		}
		ttl, e := time.ParseDuration(c.TTL)
		if e != nil || ttl < time.Second || ttl > 365*24*time.Hour {
			return nil, errors.New("token lifetime must be between 1s and 8760h")
		}
		var result Issued
		result.Token, result.Secret, err = identity.Issue(ctx, tx, target, c.Label, ttl, false)
		target += " " + result.Token.ID
		response = result
	case "revoke-token":
		owner := u.Name
		if u.Admin() {
			owner = ""
		}
		target = c.ID
		err = identity.Revoke(ctx, tx, c.ID, owner)
	case "team", "add", "remove", "grant", "revoke", "boundary", "clear-boundary":
		g := Grant{Subject: c.Subject, Role: c.Role, Scope: c.Scope}
		if c.Op == "revoke" && s.GrantOwner != nil && s.GrantOwner(g) != "" {
			return nil, ErrManagedGrant
		}
		m := Member{Team: c.Team, Name: c.Name}
		b := Boundary{Scope: c.Scope, Pools: c.Pools, Agents: c.Agents, RunAs: c.RunAs, Revision: c.Revision}
		switch c.Op {
		case "team":
			m.Team = c.Name
		case "add", "remove":
			target = c.Team + " " + c.Name
		case "grant", "revoke":
			target = g.target()
		default:
			target = strings.TrimSpace(c.Scope + " " + strings.Join(c.Pools, ",") + " " + strings.Join(c.Agents, ",") + " " + c.RunAs + " " + c.Revision)
		}
		err = u.Policy.Change(ctx, tx, c.Op, g, m, b)
		if err == nil && (c.Op == "boundary" || c.Op == "clear-boundary") {
			err = pin(ctx, tx, b, c.Op == "boundary")
		}
	default:
		return nil, errors.New("unknown access operation")
	}
	if err != nil {
		return nil, err
	}
	if c.Op != "create" {
		if err := record(ctx, tx, u.Name, c.Op, target, "ok"); err != nil {
			return nil, err
		}
	}
	if err := s.commit(ctx, tx, c); err != nil {
		return nil, err
	}
	return response, nil
}

func createAccount(ctx context.Context, tx *sql.Tx, actor string, c Change, password identity.PasswordHash) error {
	a := identity.Account{Name: c.Name, Issuer: c.Issuer, Subject: c.Subject}
	if err := identity.Create(ctx, tx, a, password); err != nil {
		return err
	}
	if err := record(ctx, tx, actor, c.Op, a.Name, "ok"); err != nil {
		return err
	}
	if c.Role == "" && c.Scope == "" {
		return nil
	}
	// Only the new account can receive this grant. The replacement policy
	// validates it against that account before the transaction can commit.
	g := Grant{Subject: a.Name, Role: c.Role, Scope: c.Scope}
	if err := insertGrant(ctx, tx, g); err != nil {
		return err
	}
	return record(ctx, tx, actor, "grant", g.target(), "ok")
}

func (s *Service) commit(ctx context.Context, tx *sql.Tx, c Change) error {
	v := s.current.Load()
	switch {
	case c.Op == "issue":
		return tx.Commit()
	case c.Op == "revoke-token" || c.Op == "password" && v.HasPassword(c.Name):
		// Invalidate outstanding snapshots without rebuilding unchanged grants.
		v = &version{v.Policy}
	default:
		var err error
		v, err = load(ctx, tx)
		if err != nil {
			return err
		}
		if v.LocalAuth() && !v.hasPasswordAdmin() {
			return ErrLastAdmin
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.current.Store(v)
	return nil
}

func pin(ctx context.Context, tx *sql.Tx, b Boundary, set bool) error {
	project, key, ok := strings.Cut(b.Scope, "/")
	if !ok {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM execution_pins WHERE project=? AND pipeline=?", project, key); err != nil {
		return err
	}
	if !set || b.RunAs == "" {
		return nil
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO execution_pins SELECT project,pipeline,digest FROM pipeline_revisions
	 WHERE project=? AND pipeline=? AND digest=?`, project, key, b.Revision)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("unknown pipeline revision")
	}
	return nil
}
