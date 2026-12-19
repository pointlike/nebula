package access

import (
	"context"
	"database/sql"
	"errors"
)

var ErrManagedGrant = errors.New("grant is managed by a declaration; remove it through its owner")

// RecordEnrollment belongs in the same transaction that consumes the
// one-time token and registers its worker, including across leader changes.
func RecordEnrollment(ctx context.Context, tx *sql.Tx, id, pool string) error {
	return record(ctx, tx, "agent:"+id, "enroll", "pool:"+pool, "ok")
}

// GrantChanges prepares only the difference against this exact policy.
// CommitConfiguration checks that the caller still holds the same snapshot.
type GrantChanges struct {
	add, remove []Grant
}

func (p *Policy) GrantChanges(next []Grant) (GrantChanges, error) {
	var delta GrantChanges
	previous := make(map[Grant]bool, len(p.Grants))
	for _, g := range p.Grants {
		previous[g] = true
	}
	for _, g := range next {
		if previous[g] {
			delete(previous, g)
			continue
		}
		if err := p.validateGrant(g); err != nil {
			return GrantChanges{}, err
		}
		delta.add = append(delta.add, g)
	}
	for _, g := range p.Grants {
		if previous[g] {
			delta.remove = append(delta.remove, g)
		}
	}
	return delta, nil
}

func (d GrantChanges) Changed() bool { return len(d.add)+len(d.remove) != 0 }

// CommitConfiguration makes ownership, grants and the configuration revision
// visible in one transaction. A failed ACL check rolls back the entire plan.
// The caller holds the admission lock and publishes only immutable data here.
func (s *Service) CommitConfiguration(ctx context.Context, u Principal, changes GrantChanges, target string,
	save func(*sql.Tx) error, publish func()) error {
	s.gate.Lock()
	defer s.gate.Unlock()
	if u.service != s || !u.Valid() || !u.Admin() {
		return ErrDenied
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := save(tx); err != nil {
		return err
	}
	for _, edits := range []struct {
		op     string
		grants []Grant
	}{{"grant", changes.add}, {"revoke", changes.remove}} {
		for _, g := range edits.grants {
			if err := u.Policy.Change(ctx, tx, edits.op, g, Member{}, Boundary{}); err != nil {
				return err
			}
			if err := record(ctx, tx, u.Name, edits.op, g.target(), "ok"); err != nil {
				return err
			}
		}
	}
	if err := record(ctx, tx, u.Name, "configuration", target, "ok"); err != nil {
		return err
	}
	if changes.Changed() {
		err = s.commit(ctx, tx, Change{Op: "configuration"})
	} else {
		err = tx.Commit()
	}
	if err == nil {
		publish()
	}
	return err
}
