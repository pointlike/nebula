package access

import (
	"context"
	"database/sql"
	"strings"
)

const Admin = "system:admin"
const Runner = "system:runner"
const Automation = "system:automation"

// Run is created by the coordinator. It is never decoded from submitted code
// or parameters. A resumed run cannot acquire a new execution identity.
type Run struct {
	Actor, Origin, RunAs string
	Scope, Revision      string
}

func (r Run) Record(ctx context.Context, tx *sql.Tx, id string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO run_access(run,actor,origin,run_as) VALUES(?,?,?,?)`, id, r.Actor, r.Origin, r.RunAs); err != nil {
		return err
	}
	return record(ctx, tx, r.Actor, "launch", strings.TrimSpace(r.Scope+" "+id+" as "+r.RunAs), "accepted")
}

func (s *Service) Run(ctx context.Context, id string) (Run, error) {
	var r Run
	err := s.readers.QueryRowContext(ctx, `SELECT actor,origin,run_as,coalesce(project||'/'||pipeline,''),coalesce(revision,'')
	 FROM run_access LEFT JOIN pipeline_runs USING(run) WHERE run=?`, id).Scan(&r.Actor, &r.Origin, &r.RunAs, &r.Scope, &r.Revision)
	return r, err
}

func (p *Policy) ForLaunch(actor, scope, revision string) Run {
	r := Run{Actor: actor, RunAs: actor, Scope: scope, Revision: revision}
	if rule := p.byScope[scope]; rule != nil && rule.binding.RunAs != "" {
		r.RunAs = rule.binding.RunAs
	}
	return r
}

func (p *Policy) Executable(r Run) bool {
	if !p.Enabled(r.Actor) || !p.Enabled(r.RunAs) {
		return false
	}
	if r.Scope == "" {
		return p.Admin(r.Actor) && r.Actor == r.RunAs
	}
	if r.Actor != Automation && !p.Can(r.Actor, "run", r.Scope) {
		return false
	}
	if rule := p.byScope[r.Scope]; rule != nil && rule.binding.RunAs != "" {
		b := rule.binding
		return b.RunAs == r.RunAs && b.Revision == r.Revision
	}
	return r.Actor == r.RunAs
}
