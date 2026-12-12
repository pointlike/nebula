package access

import (
	"context"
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
	label := "browser"
	if cli {
		label = "cli"
	}
	var out Issued
	out.Token, out.Secret, err = identity.Issue(ctx, tx, name, label, 12*time.Hour, !cli)
	if err != nil {
		return Issued{}, err
	}
	if err = record(ctx, tx, name, "login", label, "ok"); err != nil {
		return Issued{}, err
	}
	return out, tx.Commit()
}
