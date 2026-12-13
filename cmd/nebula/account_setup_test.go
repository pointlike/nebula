package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// The first request to a configured coordinator must never be enough to
// claim it. Only a holder of the bootstrap secret may use the wizard.
func TestBrowserAdminSetup(t *testing.T) {
	base := managedCoordinator(t, filepath.Join(t.TempDir(), "history.db"))
	q := coordinatorQuery(t, t.Context(), base)
	if !strings.Contains(q("", "/api/me", "", 401), `"setup":true`) {
		t.Fatal("expected a bootstrap prompt")
	}
	const body = `{"name":"first","password":"admin-password","token":"root"}`
	q("", "/auth/setup", strings.Replace(body, "root", "wrong", 1), 403)
	q("", "/auth/setup", body, 200)
	q("", "/auth/setup", body, 409)
	if !strings.Contains(q("", "/api/me", "", 401), `"setup":false`) {
		t.Fatal("setup prompt still visible")
	}
	q("root", "/auth/password", `{"current":"admin-password","password":"bad"}`, 403)
	q("root", "/api/access", "", 200)
	if raw := q("root", "/api/audit", "", 200); strings.Contains(raw, "admin-password") || strings.Contains(raw, "wrong") {
		t.Fatal("credentials in audit records")
	}
}

// Trusted-only workspaces can move to account authentication in place.
// An anonymous client and a stale browser session both lose access.
func TestLocalSignInTransition(t *testing.T) {
	t.Setenv("NEBULA_TOKEN", "")
	t.Setenv("NEBULA_RUN_TOKEN", "")
	path := filepath.Join(t.TempDir(), "history.db")
	var base string
	start := func() func() {
		ctx, cancel := context.WithCancel(t.Context())
		log := notices{make(chan string, 16)}
		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := serve(ctx, []string{"--listen", "127.0.0.1:0", "--db", path}, log); err != nil && ctx.Err() == nil {
				t.Error(err)
			}
		}()
		stop := func() { cancel(); <-done }
		t.Cleanup(stop)
		base = log.expect(t, "Nebula coordinator: ")
		return stop
	}
	stop := start()
	browser := func(path, body string, cookie *http.Cookie, want int) (*http.Cookie, string) {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req, err := http.NewRequestWithContext(t.Context(), method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Nebula-Action", "schedule")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("%s: expected %d, got %s: %s (%v)", path, want, res.Status, data, err)
		}
		if cookies := res.Cookies(); len(cookies) == 1 {
			return cookies[0], string(data)
		}
		return nil, string(data)
	}
	browser("/api/access", "", nil, 200)
	browser("/api/publish", fmt.Sprintf(`{"name":"app","pipelines":{"build":{"entry":"a.ts","sources":{"a.ts":%q}}}}`, catalogEntry), nil, 200)
	const automation = "/api/access/effective?name=system:automation&scope=app/build"
	if _, data := browser(automation, "", nil, 200); !strings.Contains(data, `"agents":["local"]`) {
		t.Fatal("local automation did not start with access to the local agent")
	}
	const creds = `{"name":"owner","password":"local-secret"}`
	req, err := http.NewRequestWithContext(t.Context(), "POST", base+"/auth/setup", strings.NewReader(creds))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("X-Nebula-Action", "schedule")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin setup: %s", res.Status)
	}
	cookie, _ := browser("/auth/setup", creds, nil, 200)
	if cookie == nil || !cookie.HttpOnly || cookie.MaxAge <= 0 {
		t.Fatal("missing protected session")
	}
	browser("/api/access", "", nil, 401)
	browser("/auth/setup", creds, nil, 409)
	browser("/api/access", `{"op":"disable","name":"user:owner"}`, cookie, 409)
	if _, data := browser(automation, "", cookie, 200); !strings.Contains(data, "No permitted agents") {
		t.Fatal("local automation retained implicit access after setup")
	}
	browser("/api/access", `{"op":"grant","subject":"system:automation","role":"use","scope":"agent:local"}`, cookie, 200)
	_, me := browser("/api/me", "", cookie, 200)
	var user struct {
		Name, SessionID                        string
		Admin, Managed, HasPassword, TokenAuth bool
	}
	if json.Unmarshal([]byte(me), &user) != nil || user.Name != "user:owner" || !user.Admin || !user.Managed ||
		!user.HasPassword || user.TokenAuth || user.SessionID == "" || strings.Contains(me, cookie.Value) {
		t.Fatal("incorrect session metadata")
	}
	stop()
	start()
	browser("/api/me", "", nil, 401)
	browser("/api/access", "", cookie, 200)
	if _, data := browser(automation, "", cookie, 200); !strings.Contains(data, `"agents":["local"]`) {
		t.Fatal("automation did not retain the explicit grant across restart")
	}
	browser("/auth/password", `{"current":"wrong","password":"bad"}`, cookie, 403)
	cleared, _ := browser("/auth/password", `{"current":"local-secret","password":"next"}`, cookie, 200)
	if cleared == nil || cleared.MaxAge >= 0 {
		t.Fatal("password change did not expire session cookie")
	}
	browser("/api/me", "", cookie, 401)
	browser("/auth/login", creds, nil, 401)
	fresh, _ := browser("/auth/login", `{"name":"owner","password":"next"}`, nil, 200)
	browser("/api/access", "", fresh, 200)
}
