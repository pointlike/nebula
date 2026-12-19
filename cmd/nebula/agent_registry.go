package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"time"

	"nebula/internal/access"
	"nebula/internal/admin"
	"nebula/internal/postgres"
	"nebula/internal/project"
)

const registrationSchema = `
CREATE TABLE IF NOT EXISTS agent_registrations(
 id TEXT PRIMARY KEY, pool TEXT NOT NULL, credential_hash TEXT NOT NULL UNIQUE,
 disabled INTEGER NOT NULL CHECK(disabled IN (0,1)), version INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS agent_enrollments(
 id TEXT PRIMARY KEY, pool TEXT NOT NULL, token_hash TEXT NOT NULL, expires INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS agent_revocations(
 credential_hash TEXT PRIMARY KEY
) WITHOUT ROWID;`

type agentRegistration struct {
	ID       string `json:"id"`
	Pool     string `json:"pool"`
	Disabled bool   `json:"disabled"`
	Source   string `json:"source"`
	Version  int64  `json:"version"`
	keyHash  string
}

// Construct once per term and replace on enrollment and membership changes.
// The scheduler, authorization fence and socket handlers only read snapshots.
type agentRegistry struct {
	byID     map[string]agentRegistration
	shared   string
	reserved map[string]bool // hashes already in use for deployment credentials
}

func agentSecret(prefix string) string {
	var b [32]byte
	rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

func agentHash(key string) string {
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func validAgentHash(hash string) bool {
	if len(hash) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil && hash == strings.ToLower(hash)
}

func validAgentSecret(key, prefix string) bool {
	random, ok := strings.CutPrefix(key, prefix)
	return ok && validAgentHash(random)
}

func (cfg serverConfig) configuredAgents() *agentRegistry {
	r := &agentRegistry{byID: map[string]agentRegistration{
		"local": {ID: "local", Pool: cmp.Or(cfg.LocalPool, "general"), Source: "local"},
	}}
	if cfg.Agents == nil {
		r.shared = agentHash(os.Getenv("NEBULA_AGENT_TOKEN"))
	}
	for id, g := range cfg.Agents {
		r.byID[id] = agentRegistration{ID: id, Pool: g.Pool, Disabled: g.Disabled, Source: "config",
			keyHash: agentHash(os.Getenv(g.TokenEnv))}
	}
	r.reserved = map[string]bool{r.shared: true, agentHash(os.Getenv("NEBULA_TOKEN")): true, agentHash(os.Getenv("NEBULA_RUN_TOKEN")): true}
	for _, a := range r.byID {
		r.reserved[a.keyHash] = true
	}
	return r
}

func (c *coordinator) registry() *agentRegistry {
	if r := c.registrations.Load(); r != nil {
		return r
	}
	return c.cfg.configuredAgents()
}

func (c *coordinator) initRegistrations(ctx context.Context) error {
	db := c.ledger.AdminDB()
	schema := registrationSchema
	if postgres.IsDB(db) {
		schema = postgres.DDL(schema)
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return err
	}
	rows, err := c.ledger.AdminReader().QueryContext(ctx, `SELECT id,pool,credential_hash,disabled,version FROM agent_registrations`)
	if err != nil {
		return err
	}
	defer rows.Close()
	r := c.cfg.configuredAgents()
	for rows.Next() {
		a := agentRegistration{Source: "enrolled"}
		if err := rows.Scan(&a.ID, &a.Pool, &a.keyHash, &a.Disabled, &a.Version); err != nil {
			return err
		}
		// Revocation releases a seat but retains the ID, version and old
		// credential digest. Never fall back to a shared token for this ID.
		if a.Disabled && a.Pool == "" {
			a.Source = "revoked"
		}
		if !project.ValidID(a.ID) || a.Source != "revoked" && !project.ValidID(a.Pool) || !validAgentHash(a.keyHash) || a.Version < 1 {
			return errors.New("invalid enrolled agent")
		}
		if _, exists := r.byID[a.ID]; exists || r.reserved[a.keyHash] {
			return fmt.Errorf("enrolled agent %q conflicts with a configured identity or credential", a.ID)
		}
		r.byID[a.ID] = a
	}
	if err := rows.Err(); err != nil {
		return err
	}
	c.registrations.Store(r)
	c.hub.Authenticate = c.authenticateAgent
	c.hub.Registration = func(id string) (string, bool) {
		a := c.registry().byID[id]
		return a.Pool, a.Disabled
	}
	return nil
}

// Unknown IDs alone may use the legacy shared token. A named identity
// (including a disabled one) can never fall through to shared access.
func (r *agentRegistry) lookup(id string) agentRegistration {
	if a, ok := r.byID[id]; ok {
		return a
	}
	if r.shared != "" && id != "" {
		return agentRegistration{ID: id, Pool: "general", Source: "shared", keyHash: r.shared}
	}
	return agentRegistration{}
}

func (c *coordinator) authenticateAgent(id, key string) (string, bool) {
	return c.authenticateWorker(id, key, false)
}

func (c *coordinator) authenticateWorker(id, key string, transfer bool) (string, bool) {
	a := c.registry().lookup(id)
	// A disabled worker may still be returning an already-authorized
	// result. The artifact handler also requires the live assignment.
	if id == "" || id == "local" || a.Disabled && !(transfer && a.Source == "enrolled") || !check(a.keyHash, agentHash(key)) {
		return "", false
	}
	if a.Source == "enrolled" && !validAgentSecret(key, agentKeyPrefix) {
		return "", false
	}
	pool, ok := c.management().Config.Pools[a.Pool]
	return a.Pool, ok && !pool.Archived
}

// A disabled or offline agent still owns its seat. Re-enabling it must
// never exceed maxAgents. Shared enrollment has no bounded set of IDs.
func (c *coordinator) validatePools(cfg admin.Config) error {
	return c.registry().validate(cfg.Pools)
}

func (r *agentRegistry) validate(pools map[string]admin.Pool) error {
	counts := make(map[string]int)
	for _, a := range r.byID {
		if a.Source == "revoked" {
			continue
		}
		p, ok := pools[a.Pool]
		if !ok || p.Archived {
			return fmt.Errorf("%w: agent %q requires active pool %q", admin.ErrConflict, a.ID, a.Pool)
		}
		counts[a.Pool]++
		if p.MaxAgents > 0 && counts[a.Pool] > p.MaxAgents {
			return fmt.Errorf("%w: pool %q exceeds maxAgents (%d)", admin.ErrConflict, a.Pool, p.MaxAgents)
		}
	}
	if p, ok := pools["general"]; r.shared != "" && (!ok || p.Archived || p.MaxAgents > 0) {
		return fmt.Errorf("%w: shared agent credentials require an active, unlimited general pool", admin.ErrConflict)
	}
	return nil
}

func (r *agentRegistry) with(a agentRegistration, pools map[string]admin.Pool) (*agentRegistry, error) {
	next := *r
	next.byID = maps.Clone(r.byID)
	next.byID[a.ID] = a
	return &next, next.validate(pools)
}

type enrollment struct {
	Token   string `json:"token"`
	Expires int64  `json:"expires"`
}

// A new leader can have a different wall clock. As with dispatch leases,
// compare enrollment deadlines in the primary's time domain.
func enrollmentNow(ctx context.Context, tx *sql.Tx, pg bool) (int64, error) {
	if !pg {
		return time.Now().UnixMicro(), nil
	}
	var now int64
	err := tx.QueryRowContext(ctx, `SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint`).Scan(&now)
	return now, err
}

func (c *coordinator) issueEnrollment(ctx context.Context, u access.Principal, id, pool string, ttl time.Duration) (enrollment, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !u.Valid() || !u.Admin() {
		return enrollment{}, access.ErrDenied
	}
	r := c.registry()
	if old, ok := r.byID[id]; ok && old.Source != "revoked" {
		return enrollment{}, fmt.Errorf("%w: agent ID is already registered", admin.ErrConflict)
	}
	if _, err := r.with(agentRegistration{ID: id, Pool: pool}, c.management().Config.Pools); err != nil {
		return enrollment{}, err
	}
	e := enrollment{Token: agentSecret(enrollmentPrefix)}
	target := "agent enrollment " + id + " in " + pool
	err := c.ledger.Access.CommitConfiguration(ctx, u, access.GrantChanges{}, target, func(tx *sql.Tx) error {
		now, err := enrollmentNow(ctx, tx, postgres.IsDB(c.ledger.AdminDB()))
		if err != nil {
			return err
		}
		e.Expires = now + ttl.Microseconds()
		if _, err := tx.ExecContext(ctx, `DELETE FROM agent_enrollments WHERE expires<=?`, now); err != nil {
			return err
		}
		// Re-issuing replaces the previous invitation for this ID.
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_enrollments(id,pool,token_hash,expires) VALUES(?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET pool=excluded.pool,token_hash=excluded.token_hash,expires=excluded.expires`,
			id, pool, agentHash(e.Token), e.Expires)
		return err
	}, func() {})
	if err != nil {
		return enrollment{}, err
	}
	return e, nil
}

type agentChange struct {
	ID      string `json:"id"`
	Version int64  `json:"version"`
	Action  string `json:"action"`
	Pool    string `json:"pool,omitempty"`
}

func (c *coordinator) changeRegistration(ctx context.Context, u access.Principal, change agentChange) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !u.Valid() || !u.Admin() {
		return access.ErrDenied
	}
	r := c.registry()
	a := r.byID[change.ID]
	if a.Source != "enrolled" || change.Version != a.Version {
		return fmt.Errorf("%w: expected the current version of an enrolled agent", admin.ErrConflict)
	}
	switch change.Action {
	case "disable", "enable":
		a.Disabled = change.Action == "disable"
	case "move":
		a.Pool = change.Pool
	case "revoke":
		if !a.Disabled {
			return fmt.Errorf("%w: disable the agent before revoking its credential", admin.ErrConflict)
		}
		a.Source, a.Pool = "revoked", ""
	default:
		return admin.ErrConflict
	}
	a.Version++
	next, err := r.with(a, c.management().Config.Pools)
	if err != nil {
		return err
	}
	var finish func(bool)
	target := "agent " + change.Action + " " + a.ID + " in " + r.byID[a.ID].Pool
	if change.Action == "move" {
		target += " to " + a.Pool
	}
	err = c.ledger.Access.CommitConfiguration(ctx, u, access.GrantChanges{}, target, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE agent_registrations SET pool=?,disabled=?,version=? WHERE id=? AND version=?`,
			a.Pool, a.Disabled, a.Version, a.ID, change.Version)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return admin.ErrConflict
		}
		if change.Action == "revoke" {
			// A replacement overwrites the registration. Retain the old
			// digest separately so later invitations cannot reuse its key.
			if _, err := tx.ExecContext(ctx, `INSERT INTO agent_revocations(credential_hash) VALUES(?)`, a.keyHash); err != nil {
				return err
			}
		}
		finish, err = c.hub.LockRegistration(a.ID, change.Action)
		return err
	}, func() { c.registrations.Store(next) })
	if finish != nil {
		finish(err == nil)
	}
	if err == nil {
		c.refreshAccessLocked()
	}
	return err
}

type enrollmentRequest struct {
	ID      string `json:"id"`
	Pool    string `json:"pool,omitempty"`
	KeyHash string `json:"keyHash"`
}

var errInvalidEnrollment = errors.New("invalid or expired enrollment")

func (c *coordinator) registerAgent(ctx context.Context, token string, req enrollmentRequest) (string, error) {
	// Keep invalid public requests out of admission and the single writer.
	hash := agentHash(token)
	var pool string
	err := c.ledger.AdminReader().QueryRowContext(ctx, `SELECT pool FROM agent_enrollments WHERE id=? AND token_hash=?`,
		req.ID, hash).Scan(&pool)
	if errors.Is(err, sql.ErrNoRows) || err == nil && req.Pool != "" && req.Pool != pool {
		return "", errInvalidEnrollment
	}
	if err != nil {
		return "", err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.registry()
	old, known := r.byID[req.ID]
	if known && old.Source != "revoked" || r.reserved[req.KeyHash] {
		return "", errInvalidEnrollment
	}
	db := c.ledger.AdminDB()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var used bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_registrations WHERE credential_hash=?)
		OR EXISTS(SELECT 1 FROM agent_revocations WHERE credential_hash=?)`, req.KeyHash, req.KeyHash).Scan(&used); err != nil {
		return "", err
	}
	if used {
		return "", errInvalidEnrollment
	}
	now, err := enrollmentNow(ctx, tx, postgres.IsDB(db))
	if err != nil {
		return "", err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM agent_enrollments WHERE id=? AND token_hash=? AND pool=? AND expires>?`,
		req.ID, hash, pool, now)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return "", errInvalidEnrollment
	}
	a := agentRegistration{ID: req.ID, Pool: pool, Source: "enrolled", Version: old.Version + 1, keyHash: req.KeyHash}
	next, err := r.with(a, c.management().Config.Pools)
	if err != nil {
		return "", err
	}
	res, err = tx.ExecContext(ctx, `INSERT INTO agent_registrations(id,pool,credential_hash,disabled,version)
		VALUES(?,?,?,0,?) ON CONFLICT(id) DO UPDATE SET pool=excluded.pool,credential_hash=excluded.credential_hash,
			disabled=0,version=excluded.version WHERE agent_registrations.disabled=1
			AND agent_registrations.pool='' AND agent_registrations.version=?`, a.ID, pool, a.keyHash, a.Version, old.Version)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return "", errInvalidEnrollment
	}
	if err := access.RecordEnrollment(ctx, tx, a.ID, pool); err != nil {
		return "", err
	}
	finish, err := c.hub.LockRegistration(a.ID, "enroll")
	if err != nil {
		return "", err
	}
	err = tx.Commit()
	if err == nil {
		c.registrations.Store(next)
	}
	finish(err == nil)
	if err != nil {
		return "", err
	}
	c.refreshAccessLocked()
	return pool, nil
}
