package identity

import (
	"bytes"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func hashed(t *testing.T, s string) PasswordHash {
	t.Helper()
	h, err := Hash(s)
	check(t, err)
	return h
}

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	check(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	_, err = db.ExecContext(t.Context(), Schema)
	check(t, err)
	return db
}

func transact(t *testing.T, db *sql.DB, f func(*sql.Tx)) {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	check(t, err)
	defer tx.Rollback()
	f(tx)
	check(t, tx.Commit())
}

func issue(t *testing.T, tx *sql.Tx, owner string, session bool) (Token, string) {
	t.Helper()
	tok, secret, err := Issue(t.Context(), tx, owner, "test", time.Hour, session)
	check(t, err)
	return tok, secret
}

func invalidToken(t *testing.T, db *sql.DB, secret string, session bool) {
	t.Helper()
	if tok, err := Authenticate(t.Context(), db, secret, session); err != ErrInvalid || tok != (Token{}) {
		t.Errorf("expected invalid credentials, got %+v, %v", tok, err)
	}
}

func TestAccountsAndBindings(t *testing.T) {
	ctx, db := t.Context(), testDB(t)
	want := []Account{
		{Name: "service:9A._-" + strings.Repeat("x", 59)},
		{Name: "service:ci"},
		{Name: "user:alice", Issuer: "https://id.test", Subject: "Alice"},
		{Name: "user:b", Issuer: "https://other.test", Subject: "Alice"},
		{Name: "user:c", Issuer: "https://id.test", Subject: "Bob", Disabled: true},
	}
	transact(t, db, func(tx *sql.Tx) {
		for _, a := range want {
			check(t, Create(ctx, tx, a, PasswordHash{}))
		}
		for _, name := range []string{"", "alice", "system:admin", "User:alice", "user:", "user:é", "user:a\n",
			"user:-bad", "user:a:b", "user:a/b", "user: with spaces", "service:.ci", "service:_ci", want[0].Name + "x"} {
			a := Account{Name: name, Issuer: "https://other.test", Subject: "Nobody"}
			if strings.HasPrefix(name, "service:") {
				a = Account{Name: name}
			}
			if Create(ctx, tx, a, PasswordHash{}) == nil {
				t.Fatalf("accepted invalid name %q", name)
			}
		}
		for _, a := range []Account{
			{Name: "user:d"}, {Name: "user:d", Issuer: "id"}, {Name: "user:d", Subject: "sub"},
			{Name: "service:d", Issuer: "id", Subject: "sub"}, want[1],
			{Name: "user:d", Issuer: want[2].Issuer, Subject: want[2].Subject},
		} {
			if Create(ctx, tx, a, PasswordHash{}) == nil {
				t.Fatalf("accepted invalid or duplicate account %+v", a)
			}
		}
		h := hashed(t, "secret")
		if Create(ctx, tx, Account{Name: "service:password"}, h) == nil || Password(ctx, tx, "service:ci", h) == nil {
			t.Fatal("service account accepted a password")
		}
		got, err := Accounts(ctx, tx)
		check(t, err)
		if !slices.Equal(got, want) {
			t.Fatalf("accounts = %+v", got)
		}
	})
	for _, a := range want[2:4] {
		if name, err := External(ctx, db, a.Issuer, a.Subject); err != nil || name != a.Name {
			t.Errorf("binding %+v: %q, %v", a, name, err)
		}
	}
	for _, pair := range [][2]string{{"", ""}, {"https://ID.test", "Alice"}, {"https://id.test/", "Alice"},
		{"https://id.test", "alice"}, {"https://id.test", "Bob"}, {"https://other.test", "Bob"}} {
		if name, err := External(ctx, db, pair[0], pair[1]); err != ErrInvalid || name != "" {
			t.Errorf("unexpected binding %q: %q, %v", pair, name, err)
		}
	}
	if name, err := Login(ctx, db, "user:alice", ""); err != ErrInvalid || name != "" {
		t.Fatalf("passwordless login: %q, %v", name, err)
	}
}

func TestPasswordReset(t *testing.T) {
	ctx, db := t.Context(), testDB(t)
	const user, password = "user:alice", "local test password"
	var session, personal string
	transact(t, db, func(tx *sql.Tx) {
		check(t, Create(ctx, tx, Account{Name: user}, hashed(t, password)))
		check(t, Create(ctx, tx, Account{Name: "user:b"}, hashed(t, password)))
		_, session = issue(t, tx, user, true)
		_, personal = issue(t, tx, user, false)
	})
	var saltA, saltB, hashA, hashB []byte
	var rounds int
	check(t, db.QueryRowContext(ctx, `SELECT a.salt,b.salt,a.password_hash,b.password_hash,a.rounds
		FROM identity_accounts a,identity_accounts b WHERE a.name=? AND b.name='user:b'`, user).
		Scan(&saltA, &saltB, &hashA, &hashB, &rounds))
	if rounds < 600_000 || len(saltA) < 16 || bytes.Equal(saltA, saltB) || bytes.Equal(hashA, hashB) || bytes.Contains(hashA, []byte(password)) {
		t.Fatal("passwords not independently salted and hashed")
	}
	if name, err := Login(ctx, db, user, password); err != nil || name != user {
		t.Fatalf("login: %q, %v", name, err)
	}
	transact(t, db, func(tx *sql.Tx) {
		if Password(ctx, tx, user, PasswordHash{}) == nil {
			t.Fatal("accepted empty password")
		}
		check(t, Password(ctx, tx, user, hashed(t, "new password")))
	})
	invalidToken(t, db, session, true)
	invalidToken(t, db, personal, false)
	for _, name := range []string{user, "user:missing", "alice"} {
		if got, err := Login(ctx, db, name, password); err != ErrInvalid || got != "" {
			t.Errorf("invalid login %q: %q, %v", name, got, err)
		}
	}
	if name, err := Login(ctx, db, user, "new password"); err != nil || name != user {
		t.Fatalf("reset login: %q, %v", name, err)
	}
	transact(t, db, func(tx *sql.Tx) { check(t, Disable(ctx, tx, user, true)) })
	if name, err := Login(ctx, db, user, "new password"); err != ErrInvalid || name != "" {
		t.Fatalf("disabled login: %q, %v", name, err)
	}
}

func TestTokenScopeExpiryAndRevocation(t *testing.T) {
	ctx, db := t.Context(), testDB(t)
	const user, service = "user:alice", "service:ci"
	var session, token Token
	var cookie, secret string
	start := time.Now()
	transact(t, db, func(tx *sql.Tx) {
		check(t, Create(ctx, tx, Account{Name: user, Issuer: "id", Subject: "a"}, PasswordHash{}))
		check(t, Create(ctx, tx, Account{Name: service}, PasswordHash{}))
		for _, name := range []string{service, "user:missing"} {
			if _, s, err := Issue(ctx, tx, name, "", time.Hour, true); err == nil || s != "" {
				t.Fatalf("issued session to %q", name)
			}
		}
		if _, s, err := Issue(ctx, tx, service, "", 0, false); err == nil || s != "" {
			t.Fatal("issued token without positive lifetime")
		}
		session, cookie = issue(t, tx, user, true)
		token, secret = issue(t, tx, service, false)
		if token.Expires < start.Add(time.Hour).UnixMicro() || token.Expires > time.Now().Add(time.Hour).UnixMicro() {
			t.Fatalf("bad token expiration %d", token.Expires)
		}
		if err := Revoke(ctx, tx, token.ID, user); err == nil {
			t.Fatal("another user revoked service token")
		}
		for name, want := range map[string][]Token{"": {token, session}, service: {token}, user: {session}} {
			got, err := Tokens(ctx, tx, name)
			check(t, err)
			if !slices.Equal(got, want) {
				t.Errorf("tokens for %q = %+v", name, got)
			}
		}
	})
	for s, want := range map[string]Token{cookie: session, secret: token} {
		if got, err := Authenticate(ctx, db, s, want.Session); err != nil || got != want {
			t.Fatalf("authenticate: %+v, %v", got, err)
		}
		invalidToken(t, db, s, !want.Session)
		invalidToken(t, db, want.ID, want.Session)
		var digest []byte
		check(t, db.QueryRowContext(ctx, `SELECT digest FROM identity_tokens WHERE id=?`, want.ID).Scan(&digest))
		if len(s) < 32 || bytes.Contains(digest, []byte(s)) {
			t.Fatal("short token or plaintext storage")
		}
		invalidToken(t, db, string(digest), want.Session)
	}
	transact(t, db, func(tx *sql.Tx) {
		_, err := tx.ExecContext(ctx, `UPDATE identity_tokens SET expires=? WHERE id=?`, time.Now().UnixMicro(), session.ID)
		check(t, err)
		check(t, Revoke(ctx, tx, token.ID, ""))
		got, err := Tokens(ctx, tx, "")
		check(t, err)
		if len(got) != 0 {
			t.Fatalf("inactive tokens: %+v", got)
		}
	})
	invalidToken(t, db, cookie, true)
	invalidToken(t, db, secret, false)
}

func TestDisableAndRollback(t *testing.T) {
	ctx, db := t.Context(), testDB(t)
	const name = "service:ci"
	var secret, other string
	transact(t, db, func(tx *sql.Tx) {
		check(t, Create(ctx, tx, Account{Name: name}, PasswordHash{}))
		check(t, Create(ctx, tx, Account{Name: "service:other"}, PasswordHash{}))
		_, secret = issue(t, tx, name, false)
		_, other = issue(t, tx, "service:other", false)
	})
	tx, err := db.BeginTx(ctx, nil)
	check(t, err)
	check(t, Disable(ctx, tx, name, true))
	check(t, tx.Rollback())
	_, err = Authenticate(ctx, db, secret, false)
	check(t, err)
	transact(t, db, func(tx *sql.Tx) {
		check(t, Disable(ctx, tx, name, true))
		if _, s, err := Issue(ctx, tx, name, "", time.Hour, false); err == nil || s != "" {
			t.Fatal("issued token to disabled account")
		}
	})
	invalidToken(t, db, secret, false)
	transact(t, db, func(tx *sql.Tx) { check(t, Disable(ctx, tx, name, false)) })
	invalidToken(t, db, secret, false)
	tok, err := Authenticate(ctx, db, other, false)
	check(t, err)
	transact(t, db, func(tx *sql.Tx) { check(t, Revoke(ctx, tx, tok.ID, tok.Name)) })
	invalidToken(t, db, other, false)
}
