package oidclogin

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

const (
	secret  = "private-client-secret"
	subject = "Tenant/Alice-42"
)

type provider struct {
	Config
	ctx        context.Context
	codes      sync.Map
	discovery  atomic.Int32
	exchanges  atomic.Int32
	keyFetches atomic.Int32
}

type grant struct {
	nonce, challenge, scenario string
}

func newProvider(t *testing.T, authMethod string, requireISS bool) *provider {
	t.Helper()
	t.Setenv("TEST_OIDC_SECRET", secret)
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	p := &provider{
		Config: Config{server.URL + "/tenant/", "client", "TEST_OIDC_SECRET", "https://app.test" + callbackPath},
		ctx:    oidc.ClientContext(t.Context(), server.Client()),
	}
	enc := base64.RawURLEncoding.EncodeToString
	mux.HandleFunc("GET /tenant/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		p.discovery.Add(1)
		metadata := map[string]any{
			"issuer": p.Issuer, "authorization_endpoint": p.Issuer + "authorize",
			"token_endpoint": p.Issuer + "token", "jwks_uri": p.Issuer + "keys",
			"id_token_signing_alg_values_supported":          []string{"EdDSA"},
			"authorization_response_iss_parameter_supported": requireISS,
		}
		if authMethod != "" {
			metadata["token_endpoint_auth_methods_supported"] = []string{authMethod}
		}
		json.NewEncoder(w).Encode(metadata)
	})
	mux.HandleFunc("GET /tenant/keys", func(w http.ResponseWriter, r *http.Request) {
		p.keyFetches.Add(1)
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
			{"kty": "OKP", "crv": "Ed25519", "alg": "EdDSA", "x": enc(public)},
		}})
	})
	mux.HandleFunc("POST /tenant/token", func(w http.ResponseWriter, r *http.Request) {
		p.exchanges.Add(1)
		value, ok := p.codes.Load(r.PostFormValue("code"))
		if !ok {
			t.Error("exchanged unknown code")
			w.WriteHeader(400)
			return
		}
		g := value.(grant)
		client, password, basic := r.BasicAuth()
		if authMethod == "client_secret_post" {
			if basic {
				t.Error("unexpected Basic authentication")
			}
			client, password = r.PostFormValue("client_id"), r.PostFormValue("client_secret")
		}
		verifier := r.PostFormValue("code_verifier")
		digest := sha256.Sum256([]byte(verifier))
		if client != p.ClientID || password != secret || r.PostFormValue("grant_type") != "authorization_code" ||
			r.PostFormValue("redirect_uri") != p.RedirectURL || len(verifier) < 43 || enc(digest[:]) != g.challenge {
			t.Error("incorrect client authentication, redirect or PKCE proof")
			w.WriteHeader(400)
			return
		}
		now := time.Now()
		claims := map[string]any{
			"iss": p.Issuer, "sub": subject, "aud": p.ClientID, "nonce": g.nonce,
			"exp": now.Add(time.Minute).Unix(), "iat": now.Unix(), "email": "private@test",
		}
		w.Header().Set("Content-Type", "application/json")
		switch g.scenario {
		case "exchange":
			http.Error(w, secret, http.StatusBadRequest)
			return
		case "redirect":
			http.Redirect(w, r, "/tenant/token", http.StatusTemporaryRedirect)
			return
		case "missing token":
			json.NewEncoder(w).Encode(map[string]string{"access_token": "private-access"})
			return
		case "issuer":
			claims["iss"] = strings.TrimSuffix(p.Issuer, "/")
		case "audience":
			claims["aud"] = "other"
		case "multiple audiences":
			claims["aud"] = []string{p.ClientID, "other"}
		case "wrong party":
			claims["azp"] = "other"
		case "expired":
			claims["exp"] = now.Add(-time.Minute).Unix()
		case "nonce":
			claims["nonce"] = "other"
		case "missing nonce":
			delete(claims, "nonce")
		case "missing subject":
			delete(claims, "sub")
		case "invalid subject":
			claims["sub"] = subject + "\x00"
		}
		payload, err := json.Marshal(claims)
		if err != nil {
			t.Error(err)
			return
		}
		input := enc([]byte(`{"alg":"EdDSA"}`)) + "." + enc(payload)
		sig := ed25519.Sign(key, []byte(input))
		if g.scenario == "signature" {
			sig[0] ^= 1
		}
		json.NewEncoder(w).Encode(map[string]string{
			"access_token": "private-access", "id_token": input + "." + enc(sig), "token_type": "Bearer",
		})
	})
	return p
}

func request(h http.Handler, method, target string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Act as the authorization endpoint: remember the challenge and nonce for
// the issued code, then construct the browser's callback parameters.
func (p *provider) authorize(t *testing.T, h http.Handler, scenario string) (url.Values, *http.Cookie) {
	t.Helper()
	origin := strings.TrimSuffix(p.RedirectURL, callbackPath)
	w := request(h, "GET", origin+loginPath)
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != 302 || !strings.HasPrefix(loc.String(), p.Issuer+"authorize?") || strings.Contains(loc.String(), secret) {
		t.Fatal("invalid authorization redirect")
	}
	q := loc.Query()
	if q.Get("client_id") != p.ClientID || q.Get("scope") != "openid" || q.Get("response_type") != "code" ||
		q.Get("redirect_uri") != p.RedirectURL || q.Get("code_challenge_method") != "S256" || q.Has("code_verifier") ||
		q.Get("nonce") == "" || q.Get("state") == "" || q.Get("nonce") == q.Get("state") {
		t.Fatal("invalid authorization parameters")
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatal("expected a flow cookie")
	}
	c := cookies[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure != strings.HasPrefix(origin, "https:") ||
		c.MaxAge <= 0 || c.MaxAge > 600 || c.Domain != "" || c.Value == "" || strings.Contains(loc.String(), c.Value) {
		t.Fatal("unsafe flow cookie")
	}
	code := rand.Text()
	p.codes.Store(code, grant{q.Get("nonce"), q.Get("code_challenge"), scenario})
	return url.Values{"state": q["state"], "code": {code}, "iss": {p.Issuer}, "session_state": {"opaque"}}, c
}

func rejected(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code < 400 || w.Code >= 500 || w.Header().Get("Location") != "" {
		t.Fatalf("expected login rejection, got %d", w.Code)
	}
	for _, value := range []string{secret, subject, "private-access", "private@test", "eyJ"} {
		if strings.Contains(w.Body.String(), value) {
			t.Fatal("login error exposed private data")
		}
	}
}

func TestLogin(t *testing.T) {
	p := newProvider(t, "", false)
	var finished atomic.Int32
	h, err := New(p.ctx, p.Config, func(w http.ResponseWriter, r *http.Request, issuer, sub string) error {
		finished.Add(1)
		if issuer != p.Issuer || sub != subject {
			t.Error("wrong identity delivered")
		}
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "ok"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	a, ca := p.authorize(t, h, "")
	b, cb := p.authorize(t, h, "")
	b.Del("iss")
	if a.Get("state") == b.Get("state") || ca.Value == cb.Value {
		t.Fatal("reused login parameters")
	}
	target := p.RedirectURL + "?" + a.Encode()
	rejected(t, request(h, "GET", target))
	rejected(t, request(h, "GET", target, cb))
	rejected(t, request(h, "GET", target, ca, cb))
	if p.exchanges.Load() != 0 {
		t.Fatal("unbound callback reached provider")
	}
	for _, login := range []struct {
		query  url.Values
		cookie *http.Cookie
	}{{a, ca}, {b, cb}} {
		w := request(h, "GET", p.RedirectURL+"?"+login.query.Encode(), login.cookie)
		cookies := w.Result().Cookies()
		if w.Code != 303 || w.Header().Get("Location") != "/" || w.Header().Get("Cache-Control") != "no-store" ||
			w.Header().Get("Referrer-Policy") != "no-referrer" || len(cookies) != 2 || cookies[0].Name != login.cookie.Name ||
			cookies[0].MaxAge >= 0 || cookies[1].Name != "session" {
			t.Fatal("expected session, expired flow cookie and safe redirect")
		}
	}
	rejected(t, request(h, "GET", target, ca))
	if p.discovery.Load() != 1 || p.keyFetches.Load() != 1 || p.exchanges.Load() != 2 || finished.Load() != 2 {
		t.Fatal("repeated discovery, key fetch or exchange")
	}
}

func TestAdvertisedProviderOptions(t *testing.T) {
	p := newProvider(t, "client_secret_post", true)
	p.RedirectURL = "http://localhost:80" + callbackPath
	h, err := New(p.ctx, p.Config, func(http.ResponseWriter, *http.Request, string, string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	target := "http://localhost" + callbackPath + "?"
	q, cookie := p.authorize(t, h, "")
	q.Del("iss")
	rejected(t, request(h, "GET", target+q.Encode(), cookie))
	q, cookie = p.authorize(t, h, "")
	w := request(h, "GET", target+q.Encode(), cookie)
	if w.Code != 303 || p.exchanges.Load() != 1 {
		t.Fatal("expected only the issuer-bound callback to complete")
	}
}

func TestStrictCallback(t *testing.T) {
	p := newProvider(t, "", false)
	p.RedirectURL = "http://127.0.0.1:8080" + callbackPath
	h, err := New(p.ctx, p.Config, func(http.ResponseWriter, *http.Request, string, string) error {
		t.Fatal("unexpected session")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{"&code=second", "&state=second", "&iss=other", "&error=", "&id_token=front", "&bad=%zz", "&next=evil"} {
		q, cookie := p.authorize(t, h, "")
		rejected(t, request(h, "GET", p.RedirectURL+"?"+q.Encode()+extra, cookie))
	}
	for _, key := range []string{"code", "state", "iss"} {
		q, cookie := p.authorize(t, h, "")
		q.Set(key, "")
		rejected(t, request(h, "GET", p.RedirectURL+"?"+q.Encode(), cookie))
	}
	bad, c := p.authorize(t, h, "")
	bad.Set("code", "invalid\ncode")
	rejected(t, request(h, "GET", p.RedirectURL+"?"+bad.Encode(), c))
	q, cookie := p.authorize(t, h, "")
	target := p.RedirectURL + "?" + q.Encode()
	rejected(t, request(h, "POST", target, cookie))
	rejected(t, request(h, "HEAD", target, cookie))
	rejected(t, request(h, "GET", strings.Replace(target, "8080", "8000", 1), cookie))
	rejected(t, request(h, "GET", strings.Replace(target, "callback", "call%62ack", 1), cookie))
	rejected(t, request(h, "GET", target+"&error=denied&error_description="+secret, cookie))
	rejected(t, request(h, "GET", target, cookie))
	if p.exchanges.Load() != 0 {
		t.Fatal("invalid callback reached provider")
	}
}

func TestLoginRejection(t *testing.T) {
	p := newProvider(t, "", false)
	var finished int
	h, err := New(p.ctx, p.Config, func(http.ResponseWriter, *http.Request, string, string) error {
		finished++
		return errors.New("unprovisioned " + subject)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"exchange", "redirect", "missing token", "signature", "expired", "issuer", "audience",
		"multiple audiences", "wrong party", "nonce", "missing nonce", "missing subject", "invalid subject", "unprovisioned"} {
		t.Run(scenario, func(t *testing.T) {
			before := p.exchanges.Load()
			q, cookie := p.authorize(t, h, scenario)
			target := p.RedirectURL + "?" + q.Encode()
			rejected(t, request(h, "GET", target, cookie))
			rejected(t, request(h, "GET", target, cookie))
			want := 0
			if scenario == "unprovisioned" {
				want = 1
			}
			if p.exchanges.Load() != before+1 || finished != want {
				t.Fatal("unexpected exchange or provisioning attempt")
			}
		})
	}
}

func TestConfiguration(t *testing.T) {
	p := newProvider(t, "", false)
	finish := func(http.ResponseWriter, *http.Request, string, string) error { return nil }
	for _, invalid := range []func(*Config){
		func(c *Config) { c.Issuer = "http://id.test" },
		func(c *Config) { c.Issuer += "?query" },
		func(c *Config) { c.ClientID = "" },
		func(c *Config) { c.SecretEnv = "" },
		func(c *Config) { c.RedirectURL = "http://localhost.test" + callbackPath },
		func(c *Config) { c.RedirectURL = "https://" + secret + "@app.test" + callbackPath },
		func(c *Config) { c.RedirectURL = "https://app.test/callback" },
		func(c *Config) { c.RedirectURL += "?next=evil" },
		func(c *Config) { c.RedirectURL += "#fragment" },
	} {
		c := p.Config
		invalid(&c)
		if _, err := New(p.ctx, c, finish); err == nil || strings.Contains(err.Error(), secret) {
			t.Fatal("invalid configuration accepted or disclosed")
		}
	}
	t.Setenv(p.SecretEnv, "")
	if _, err := New(p.ctx, p.Config, finish); err == nil || p.discovery.Load() != 0 {
		t.Fatal("configuration must be validated before discovery")
	}
}

func TestUnsafeDiscovery(t *testing.T) {
	t.Setenv("TEST_OIDC_SECRET", secret)
	for _, field := range []string{"issuer", "authorization_endpoint", "token_endpoint", "jwks_uri", "pkce", "failure"} {
		t.Run(field, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if field == "failure" {
					http.Error(w, secret, http.StatusBadGateway)
					return
				}
				base := "http://" + r.Host
				metadata := map[string]any{
					"issuer": base, "authorization_endpoint": base + "/auth",
					"token_endpoint": base + "/token", "jwks_uri": base + "/keys",
				}
				if field == "pkce" {
					metadata["code_challenge_methods_supported"] = []string{"plain"}
				} else {
					metadata[field] = "http://id.test/" + secret
				}
				json.NewEncoder(w).Encode(metadata)
			}))
			defer s.Close()
			c := Config{s.URL, "client", "TEST_OIDC_SECRET", "http://[::1]" + callbackPath}
			_, err := New(t.Context(), c, func(http.ResponseWriter, *http.Request, string, string) error { return nil })
			if err == nil || strings.Contains(err.Error(), secret) {
				t.Fatal("unsafe discovery document accepted or disclosed")
			}
		})
	}
}

func TestFlowLifetimeAndSingleUse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var pending flows
		first := pending.begin()
		for range maxFlows {
			pending.begin()
		}
		if _, ok := pending.take(first.state, first.binding); ok {
			t.Fatal("oldest flow not evicted")
		}
		old := pending.begin()
		time.Sleep(flowTTL)
		if _, ok := pending.take(old.state, old.binding); ok {
			t.Fatal("expired flow accepted")
		}
		active := pending.begin()
		var wins atomic.Int32
		for range 10 {
			go func() {
				if _, ok := pending.take(active.state, active.binding); ok {
					wins.Add(1)
				}
			}()
		}
		synctest.Wait()
		if wins.Load() != 1 {
			t.Fatal("concurrent callbacks must consume a flow exactly once")
		}
	})
}
