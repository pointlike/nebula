// Package oidclogin authenticates browser logins against one OpenID Connect issuer.
// Account provisioning and session management belong to the caller.
package oidclogin

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	loginPath    = "/auth/oidc/login"
	callbackPath = "/auth/oidc/callback"
)

type Config struct {
	Issuer      string `json:"issuer"`
	ClientID    string `json:"clientId"`
	SecretEnv   string `json:"secretEnv"`
	RedirectURL string `json:"redirectUrl"`
}

type handler struct {
	issuer     string
	requireISS bool
	host       string
	cookie     http.Cookie
	client     *http.Client
	oauth      oauth2.Config
	verifier   *oidc.IDTokenVerifier
	pending    flows
	finish     func(http.ResponseWriter, *http.Request, string, string) error
}

func secureURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.Contains(raw, "#") {
		return nil
	}
	host := u.Hostname()
	if u.Scheme == "https" || u.Scheme == "http" && (host == "localhost" || net.ParseIP(host).IsLoopback()) {
		return u
	}
	return nil
}

// Browsers omit default ports from the Host header.
func originHost(host string, secure bool) string {
	if secure {
		return strings.TrimSuffix(host, ":443")
	}
	return strings.TrimSuffix(host, ":80")
}

// New discovers the provider once and shares its verifier and key cache across
// requests. Both routes must be served at the registered redirect origin.
// finish receives the verified issuer and subject verbatim. It should set a
// session cookie only on success and leave the response body and status to New.
func New(ctx context.Context, c Config, finish func(http.ResponseWriter, *http.Request, string, string) error) (http.Handler, error) {
	issuer := secureURL(c.Issuer)
	if issuer == nil || issuer.RawQuery != "" || issuer.ForceQuery {
		return nil, errors.New("invalid OIDC issuer URL")
	}
	redirect := secureURL(c.RedirectURL)
	if redirect == nil || redirect.EscapedPath() != callbackPath || redirect.RawQuery != "" || redirect.ForceQuery {
		return nil, errors.New("invalid OIDC redirect URL: expected " + callbackPath)
	}
	if strings.TrimSpace(c.ClientID) == "" || finish == nil {
		return nil, errors.New("OIDC requires a client ID and session handler")
	}
	secret := os.Getenv(c.SecretEnv)
	if ok, _ := regexp.MatchString(`^[a-zA-Z_][a-zA-Z_0-9]{0,127}$`, c.SecretEnv); !ok || secret == "" {
		return nil, errors.New("OIDC secretEnv must name a nonempty client secret")
	}

	// Do not forward credentials or accept a downgrade via a provider redirect.
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	if custom, _ := ctx.Value(oauth2.HTTPClient).(*http.Client); custom != nil {
		client.Transport = custom.Transport
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, client), c.Issuer)
	if err != nil {
		// Discovery, exchange and verification errors can include raw provider data.
		return nil, errors.New("OIDC provider discovery failed")
	}
	endpoint := provider.Endpoint()
	var meta struct {
		Keys        string   `json:"jwks_uri"`
		AuthMethods []string `json:"token_endpoint_auth_methods_supported"`
		Challenges  []string `json:"code_challenge_methods_supported"`
		RequireISS  bool     `json:"authorization_response_iss_parameter_supported"`
	}
	if provider.Claims(&meta) != nil || secureURL(meta.Keys) == nil || secureURL(endpoint.AuthURL) == nil || secureURL(endpoint.TokenURL) == nil {
		return nil, errors.New("invalid OIDC provider endpoints")
	}
	if len(meta.Challenges) != 0 && !slices.Contains(meta.Challenges, "S256") {
		return nil, errors.New("OIDC provider does not support S256 PKCE")
	}
	// Pin the advertised secret method rather than retrying a failed exchange.
	endpoint.AuthStyle = oauth2.AuthStyleInHeader
	if len(meta.AuthMethods) > 0 && !slices.Contains(meta.AuthMethods, "client_secret_basic") {
		if !slices.Contains(meta.AuthMethods, "client_secret_post") {
			return nil, errors.New("OIDC provider does not support client secret authentication")
		}
		endpoint.AuthStyle = oauth2.AuthStyleInParams
	}
	cookie := http.Cookie{Name: "nebula-oidc", Path: callbackPath, HttpOnly: true, SameSite: http.SameSiteLaxMode}
	if redirect.Scheme == "https" {
		cookie.Name, cookie.Path, cookie.Secure = "__Host-nebula-oidc", "/", true
	}
	return &handler{
		issuer: c.Issuer, requireISS: meta.RequireISS, host: originHost(redirect.Host, cookie.Secure),
		cookie: cookie, client: client,
		oauth: oauth2.Config{
			ClientID: c.ClientID, ClientSecret: secret, Endpoint: endpoint,
			RedirectURL: c.RedirectURL, Scopes: []string{oidc.ScopeOpenID},
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: c.ClientID}),
		finish:   finish,
	}, nil
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if (r.TLS != nil) != h.cookie.Secure || !strings.EqualFold(originHost(r.Host, h.cookie.Secure), h.host) {
		http.Error(w, "invalid login origin", http.StatusBadRequest)
		return
	}
	switch r.URL.EscapedPath() {
	case loginPath:
		f := h.pending.begin()
		cookie := h.cookie
		cookie.Value, cookie.MaxAge = f.binding, int(flowTTL/time.Second)
		http.SetCookie(w, &cookie)
		target := h.oauth.AuthCodeURL(f.state, oidc.Nonce(f.nonce), oauth2.S256ChallengeOption(f.verifier))
		http.Redirect(w, r, target, http.StatusFound)
	case callbackPath:
		id := h.callback(w, r)
		if id == nil || h.finish(w, r, id.Issuer, id.Subject) != nil {
			http.Error(w, "OIDC login failed", http.StatusForbidden)
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	default:
		http.NotFound(w, r)
	}
}

func (h *handler) callback(w http.ResponseWriter, r *http.Request) *oidc.IDToken {
	if len(r.URL.RawQuery) > 16<<10 {
		return nil
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	cookies := r.CookiesNamed(h.cookie.Name)
	if err != nil || len(q["state"]) != 1 || len(cookies) != 1 {
		return nil
	}
	f, ok := h.pending.take(q.Get("state"), cookies[0].Value)
	if !ok {
		return nil
	}
	cookie := h.cookie
	cookie.MaxAge = -1
	http.SetCookie(w, &cookie)

	// Only a code response is valid here, never a front-channel token or
	// provider error. Check RFC 9207 issuer identification when supported.
	for key, values := range q {
		if len(values) != 1 {
			return nil
		}
		switch key {
		case "state", "code", "iss", "session_state":
		default:
			return nil
		}
	}
	code := q.Get("code")
	if !printable(code) || (h.requireISS || q.Has("iss")) && q.Get("iss") != h.issuer {
		return nil
	}
	return h.exchange(oidc.ClientContext(r.Context(), h.client), code, f)
}

func (h *handler) exchange(ctx context.Context, code string, f flow) *oidc.IDToken {
	token, err := h.oauth.Exchange(ctx, code, oauth2.VerifierOption(f.verifier))
	if err != nil {
		return nil
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok || raw == "" {
		return nil
	}
	id, err := h.verifier.Verify(ctx, raw)
	if err != nil || id.Issuer != h.issuer || id.Nonce != f.nonce || len(id.Subject) > 255 || !printable(id.Subject) {
		return nil
	}
	// The verifier checks audience membership but not the authorized party.
	var claims struct {
		Party *string `json:"azp"`
	}
	if id.Claims(&claims) != nil || claims.Party == nil && len(id.Audience) != 1 ||
		claims.Party != nil && *claims.Party != h.oauth.ClientID {
		return nil
	}
	return id
}

// OAuth authorization codes and OIDC subject identifiers are ASCII. Never
// normalize an identifier before comparing it with a provisioned account.
func printable(s string) bool {
	for _, c := range s {
		if c < ' ' || c > '~' {
			return false
		}
	}
	return strings.TrimSpace(s) != ""
}
