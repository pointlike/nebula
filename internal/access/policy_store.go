package access

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

const PolicySchema string = `
CREATE TABLE IF NOT EXISTS access_setup (
	id INTEGER PRIMARY KEY CHECK(id=1), local_auth INTEGER NOT NULL CHECK(local_auth IN (0,1))
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS access_teams (
	team TEXT PRIMARY KEY
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS access_members (
	team TEXT NOT NULL, name TEXT NOT NULL, PRIMARY KEY(team,name)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS access_grants (
	subject TEXT NOT NULL, role TEXT NOT NULL, scope TEXT NOT NULL, PRIMARY KEY(subject,role,scope)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS access_boundaries (
	scope TEXT PRIMARY KEY, pools TEXT NOT NULL, agents TEXT NOT NULL,
	run_as TEXT NOT NULL, revision TEXT NOT NULL
) WITHOUT ROWID;
`

func policyRows(ctx context.Context, tx *sql.Tx, query string, scan func(*sql.Rows) error) error {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// LoadPolicy reads and compiles one transaction's rules and account states.
// The resulting snapshot retains neither the transaction nor the caller's map.
func LoadPolicy(ctx context.Context, tx *sql.Tx, accounts map[string]bool) (*Policy, error) {
	p := &Policy{Teams: []string{}, Members: []Member{}, Grants: []Grant{}, Boundaries: []Boundary{}}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM access_setup WHERE local_auth=1)`).Scan(&p.localAuth); err != nil {
		return nil, err
	}
	err := policyRows(ctx, tx, `SELECT team FROM access_teams`, func(rows *sql.Rows) error {
		var team string
		if err := rows.Scan(&team); err != nil {
			return err
		}
		p.Teams = append(p.Teams, team)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// hasTeam uses binary search. A database's locale need not match Go's
	// byte ordering, even for ASCII team names.
	slices.Sort(p.Teams)
	err = policyRows(ctx, tx, `SELECT team,name FROM access_members ORDER BY team,name`, func(rows *sql.Rows) error {
		var m Member
		if err := rows.Scan(&m.Team, &m.Name); err != nil {
			return err
		}
		p.Members = append(p.Members, m)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = policyRows(ctx, tx, `SELECT subject,role,scope FROM access_grants ORDER BY subject,role,scope`, func(rows *sql.Rows) error {
		var g Grant
		if err := rows.Scan(&g.Subject, &g.Role, &g.Scope); err != nil {
			return err
		}
		p.Grants = append(p.Grants, g)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = policyRows(ctx, tx, `SELECT scope,pools,agents,run_as,revision FROM access_boundaries ORDER BY scope`, func(rows *sql.Rows) error {
		var b Boundary
		var pools, agents []byte
		if err := rows.Scan(&b.Scope, &pools, &agents, &b.RunAs, &b.Revision); err != nil {
			return err
		}
		if err := json.Unmarshal(pools, &b.Pools); err != nil {
			return err
		}
		if err := json.Unmarshal(agents, &b.Agents); err != nil {
			return err
		}
		if b.Pools == nil || b.Agents == nil {
			return errors.New("expected pool and agent arrays in boundary")
		}
		p.Boundaries = append(p.Boundaries, b)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := p.compile(accounts); err != nil {
		return nil, err
	}
	return p, nil
}

func boundaryList(ids []string) string {
	if len(ids) == 0 {
		return "[]"
	}
	data, _ := json.Marshal(ids) // Validated ASCII strings.
	return string(data)
}

func insertGrant(ctx context.Context, tx *sql.Tx, g Grant) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO access_grants(subject,role,scope) VALUES(?,?,?) ON CONFLICT DO NOTHING`,
		g.Subject, g.Role, g.Scope)
	return err
}

// Change validates and writes a single edit without changing the live snapshot.
// The caller loads the replacement in tx and publishes it only after commit.
func (p *Policy) Change(ctx context.Context, tx *sql.Tx, op string, g Grant, m Member, b Boundary) error {
	var err error
	switch op {
	case "team":
		if !validTeam(m.Team) {
			return errors.New("invalid team name")
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO access_teams(team) VALUES(?) ON CONFLICT DO NOTHING`, m.Team)
	case "add", "remove":
		if err := p.validateMember(m); err != nil {
			return err
		}
		query := `INSERT INTO access_members(team,name) VALUES(?,?) ON CONFLICT DO NOTHING`
		if op == "remove" {
			query = `DELETE FROM access_members WHERE team=? AND name=?`
		}
		_, err = tx.ExecContext(ctx, query, m.Team, m.Name)
	case "grant", "revoke":
		if err := p.validateGrant(g); err != nil {
			return err
		}
		if op == "grant" {
			return insertGrant(ctx, tx, g)
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM access_grants WHERE subject=? AND role=? AND scope=?`, g.Subject, g.Role, g.Scope)
	case "boundary":
		if err := p.validateBoundary(b); err != nil {
			return err
		}
		// A later disable must remain possible. Keep the exact binding on load
		// so a disabled execution principal fails closed instead of falling back.
		if b.RunAs != "" && !p.Enabled(b.RunAs) {
			return errors.New("runAs requires an enabled service account")
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO access_boundaries(scope,pools,agents,run_as,revision) VALUES(?,?,?,?,?)
			ON CONFLICT(scope) DO UPDATE SET pools=excluded.pools,agents=excluded.agents,
			run_as=excluded.run_as,revision=excluded.revision`,
			b.Scope, boundaryList(b.Pools), boundaryList(b.Agents), b.RunAs, b.Revision)
	case "clear-boundary":
		if !validCatalogScope(b.Scope) {
			return errors.New("expected a project or pipeline boundary")
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM access_boundaries WHERE scope=?`, b.Scope)
	default:
		return errors.New("unknown policy operation")
	}
	return err
}
