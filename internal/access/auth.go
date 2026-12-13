package access

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"nebula/internal/identity"
)

type Principal struct {
	*Policy
	Name    string
	Token   identity.Token
	service *Service
	version *version
}

func (u Principal) Admin() bool                   { return u.Policy.Admin(u.Name) }
func (u Principal) Can(action, scope string) bool { return u.Policy.Can(u.Name, action, scope) }
func (u Principal) Valid() bool {
	return u.service != nil && u.version == u.service.current.Load() && (u.Token.Expires == 0 || u.Token.Expires > time.Now().UnixMicro())
}

func (s *Service) System(name string) Principal {
	v := s.current.Load()
	return Principal{Policy: v.Policy, Name: name, service: s, version: v}
}

func (s *Service) Authenticate(ctx context.Context, secret string, session bool) (Principal, error) {
	u := s.System("")
	t, err := identity.Authenticate(ctx, s.readers, secret, session)
	if err != nil || !u.Valid() {
		return Principal{}, ErrDenied
	}
	u.Name, u.Token = t.Name, t
	return u, nil
}

// Setup creates the first named administrator and browser session together.
// Only a trusted loopback caller may opt into token-free local sign-in.
func (s *Service) Setup(ctx context.Context, name, password string, local bool) (Issued, error) {
	if !s.Policy().NeedsSetup() {
		return Issued{}, ErrDenied
	}
	id := strings.TrimPrefix(name, "user:")
	if !validSubjectID(id) {
		return Issued{}, errors.New("invalid account name")
	}
	hash, err := identity.Hash(password)
	if err != nil {
		return Issued{}, err
	}
	s.gate.Lock()
	defer s.gate.Unlock()
	if !s.Policy().NeedsSetup() {
		return Issued{}, ErrDenied
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Issued{}, err
	}
	defer tx.Rollback()
	// Check durable state too, even if this snapshot predates another writer.
	res, err := tx.ExecContext(ctx, `INSERT INTO access_setup(id,local_auth)
		SELECT 1,? WHERE NOT EXISTS (SELECT 1 FROM identity_accounts) ON CONFLICT DO NOTHING`, local)
	if err != nil {
		return Issued{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Issued{}, err
	}
	if n != 1 {
		return Issued{}, ErrDenied
	}
	c := Change{Op: "setup", Name: "user:" + id, Role: "admin", Scope: "*"}
	if err := createAccount(ctx, tx, Admin, c, hash); err != nil {
		return Issued{}, err
	}
	out, err := loginCredential(ctx, tx, c.Name, false)
	if err != nil {
		return Issued{}, err
	}
	if err := s.commit(ctx, tx, c); err != nil {
		return Issued{}, err
	}
	return out, nil
}

// ChangePassword requires a browser session and proof of the current password.
// The password write also revokes all credentials, including this session.
func (s *Service) ChangePassword(ctx context.Context, u Principal, current, next string) error {
	if u.service != s || !u.Valid() || !u.Token.Session || u.Token.ID == "" || u.Token.Name != u.Name ||
		!strings.HasPrefix(u.Name, "user:") || !u.HasPassword(u.Name) {
		return ErrDenied
	}
	if _, err := identity.Login(ctx, s.readers, u.Name, current); err != nil {
		return ErrDenied
	}
	_, err := s.apply(ctx, u, Change{Op: "password", Name: u.Name, Password: next})
	return err
}

func (s *Service) Login(ctx context.Context, name, password string, cli bool) (Issued, error) {
	if !strings.HasPrefix(name, "user:") {
		name = "user:" + name
	}
	v := s.current.Load()
	owner, err := identity.Login(ctx, s.readers, name, password)
	if err != nil {
		return Issued{}, ErrDenied
	}
	return s.issueLogin(ctx, v, owner, cli)
}

func (s *Service) External(ctx context.Context, issuer, subject string) (Issued, error) {
	v := s.current.Load()
	owner, err := identity.External(ctx, s.readers, issuer, subject)
	if err != nil {
		return Issued{}, ErrDenied
	}
	return s.issueLogin(ctx, v, owner, false)
}

func (s *Service) issueLogin(ctx context.Context, v *version, name string, cli bool) (Issued, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if v != s.current.Load() {
		return Issued{}, ErrDenied
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Issued{}, err
	}
	defer tx.Rollback()
	out, err := loginCredential(ctx, tx, name, cli)
	if err != nil {
		return Issued{}, err
	}
	return out, tx.Commit()
}

func loginCredential(ctx context.Context, tx *sql.Tx, name string, cli bool) (Issued, error) {
	label := "browser"
	if cli {
		label = "cli"
	}
	token, secret, err := identity.Issue(ctx, tx, name, label, 12*time.Hour, !cli)
	if err != nil {
		return Issued{}, err
	}
	if err = record(ctx, tx, name, "login", label, "ok"); err != nil {
		return Issued{}, err
	}
	return Issued{Token: token, Secret: secret}, nil
}
