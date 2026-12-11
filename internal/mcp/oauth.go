package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Token is stored per server URL in $AURUM_HOME/mcp-tokens.json (0600).
type Token struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Expiry       time.Time `json:"expiry,omitempty"`
	TokenURL     string    `json:"token_url"`
	ClientID     string    `json:"client_id"`
	ClientSecret string    `json:"client_secret,omitempty"`
	Resource     string    `json:"resource,omitempty"`
}

type TokenStore struct {
	Path string
	mu   sync.Mutex
}

func (s *TokenStore) all() map[string]Token {
	m := map[string]Token{}
	if b, err := os.ReadFile(s.Path); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func (s *TokenStore) Get(server string) (Token, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.all()[server]
	return t, ok
}

func (s *TokenStore) Put(server string, t Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.all()
	m[server] = t
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	return os.WriteFile(s.Path, b, 0o600)
}

func (s *TokenStore) Delete(server string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.all()
	delete(m, server)
	b, _ := json.MarshalIndent(m, "", "  ")
	return os.WriteFile(s.Path, b, 0o600)
}

type authMeta struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RegistrationEndpoint  string   `json:"registration_endpoint"`
	ScopesSupported       []string `json:"scopes_supported"`
}

var (
	resMetaRe = regexp.MustCompile(`resource_metadata="([^"]+)"`)
	scopeRe   = regexp.MustCompile(`scope="([^"]+)"`)
)

func getJSON(ctx context.Context, c *http.Client, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("accept", "application/json")
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("GET %s: %d", u, res.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(v)
}

// discover finds the authorization server for an MCP server URL, following
// RFC 9728 (protected resource metadata) then RFC 8414 / OIDC discovery.
func discover(ctx context.Context, c *http.Client, serverURL, wwwAuth string) (authMeta, string, string, error) {
	su, err := url.Parse(serverURL)
	if err != nil {
		return authMeta{}, "", "", err
	}
	origin := su.Scheme + "://" + su.Host
	resource := origin + strings.TrimSuffix(su.Path, "/")

	prmURLs := []string{}
	if m := resMetaRe.FindStringSubmatch(wwwAuth); m != nil {
		prmURLs = append(prmURLs, m[1])
	}
	prmURLs = append(prmURLs, origin+"/.well-known/oauth-protected-resource"+su.Path, origin+"/.well-known/oauth-protected-resource")
	authServer := origin
	for _, u := range prmURLs {
		var prm struct {
			Resource             string   `json:"resource"`
			AuthorizationServers []string `json:"authorization_servers"`
		}
		if getJSON(ctx, c, u, &prm) == nil && len(prm.AuthorizationServers) > 0 {
			authServer = strings.TrimSuffix(prm.AuthorizationServers[0], "/")
			if prm.Resource != "" {
				resource = prm.Resource
			}
			break
		}
	}
	scope := ""
	if m := scopeRe.FindStringSubmatch(wwwAuth); m != nil {
		scope = m[1]
	}

	au, _ := url.Parse(authServer)
	aorigin, apath := au.Scheme+"://"+au.Host, strings.TrimSuffix(au.Path, "/")
	for _, u := range []string{
		aorigin + "/.well-known/oauth-authorization-server" + apath,
		aorigin + "/.well-known/openid-configuration" + apath,
		authServer + "/.well-known/openid-configuration",
	} {
		var m authMeta
		if getJSON(ctx, c, u, &m) == nil && m.AuthorizationEndpoint != "" && m.TokenEndpoint != "" {
			if scope == "" {
				scope = strings.Join(m.ScopesSupported, " ")
			}
			return m, resource, scope, nil
		}
	}
	// Last resort: conventional endpoints on the auth server.
	return authMeta{AuthorizationEndpoint: authServer + "/authorize", TokenEndpoint: authServer + "/token",
		RegistrationEndpoint: authServer + "/register"}, resource, scope, nil
}

// Login runs the authorization-code + PKCE flow with a loopback redirect.
// open is called with the URL the user must visit (defaults to the browser).
func Login(ctx context.Context, c *http.Client, serverURL, wwwAuth, clientID string, open func(string) error) (Token, error) {
	meta, resource, scope, err := discover(ctx, c, serverURL, wwwAuth)
	if err != nil {
		return Token{}, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return Token{}, err
	}
	defer ln.Close()
	redirect := fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)

	secret := ""
	if clientID == "" {
		if meta.RegistrationEndpoint == "" {
			return Token{}, fmt.Errorf("server has no dynamic registration; set oauth.client_id in mcp.json")
		}
		clientID, secret, err = register(ctx, c, meta.RegistrationEndpoint, redirect)
		if err != nil {
			return Token{}, fmt.Errorf("client registration: %w", err)
		}
	}

	verifier, state := randString(48), randString(24)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"state": {state}, "resource": {resource},
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	authURL := meta.AuthorizationEndpoint + "?" + q.Encode()

	type result struct {
		code string
		err  error
	}
	ch := make(chan result, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		v := r.URL.Query()
		switch {
		case v.Get("state") != state:
			ch <- result{err: fmt.Errorf("state mismatch")}
		case v.Get("error") != "":
			ch <- result{err: fmt.Errorf("%s: %s", v.Get("error"), v.Get("error_description"))}
		default:
			ch <- result{code: v.Get("code")}
		}
		io.WriteString(w, "<html><body style=\"font-family:sans-serif\"><h3>aurum is connected. You can close this tab.</h3></body></html>")
	})}
	go srv.Serve(ln)
	defer srv.Close()

	if open == nil {
		open = OpenBrowser
	}
	if err := open(authURL); err != nil {
		fmt.Fprintf(os.Stderr, "open this URL to sign in:\n%s\n", authURL)
	}
	var res result
	select {
	case res = <-ch:
	case <-ctx.Done():
		return Token{}, fmt.Errorf("login timed out")
	}
	if res.err != nil {
		return Token{}, res.err
	}
	tok, err := exchange(ctx, c, meta.TokenEndpoint, url.Values{
		"grant_type": {"authorization_code"}, "code": {res.code}, "redirect_uri": {redirect},
		"client_id": {clientID}, "code_verifier": {verifier}, "resource": {resource},
	}, secret)
	if err != nil {
		return Token{}, err
	}
	tok.TokenURL, tok.ClientID, tok.ClientSecret, tok.Resource = meta.TokenEndpoint, clientID, secret, resource
	return tok, nil
}

// Refresh exchanges a refresh token for a new access token.
func Refresh(ctx context.Context, c *http.Client, t Token) (Token, error) {
	if t.RefreshToken == "" {
		return Token{}, fmt.Errorf("no refresh token")
	}
	v := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {t.RefreshToken}, "client_id": {t.ClientID}}
	if t.Resource != "" {
		v.Set("resource", t.Resource)
	}
	nt, err := exchange(ctx, c, t.TokenURL, v, t.ClientSecret)
	if err != nil {
		return Token{}, err
	}
	if nt.RefreshToken == "" {
		nt.RefreshToken = t.RefreshToken
	}
	nt.TokenURL, nt.ClientID, nt.ClientSecret, nt.Resource = t.TokenURL, t.ClientID, t.ClientSecret, t.Resource
	return nt, nil
}

func exchange(ctx context.Context, c *http.Client, tokenURL string, form url.Values, secret string) (Token, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("content-type", "application/x-www-form-urlencoded")
	req.Header.Set("accept", "application/json")
	if secret != "" {
		req.SetBasicAuth(form.Get("client_id"), secret)
	}
	res, err := c.Do(req)
	if err != nil {
		return Token{}, err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != 200 {
		return Token{}, fmt.Errorf("token endpoint %d: %.200s", res.StatusCode, body)
	}
	var tr struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return Token{}, fmt.Errorf("bad token response")
	}
	t := Token{AccessToken: tr.AccessToken, RefreshToken: tr.RefreshToken}
	if tr.ExpiresIn > 0 {
		t.Expiry = time.Now().Add(time.Duration(tr.ExpiresIn-30) * time.Second)
	}
	return t, nil
}

func register(ctx context.Context, c *http.Client, endpoint, redirect string) (string, string, error) {
	body, _ := json.Marshal(map[string]any{
		"client_name": "aurum", "redirect_uris": []string{redirect},
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	req, _ := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(string(body)))
	req.Header.Set("content-type", "application/json")
	res, err := c.Do(req)
	if err != nil {
		return "", "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 && res.StatusCode != 201 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		return "", "", fmt.Errorf("%d: %s", res.StatusCode, b)
	}
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil || out.ClientID == "" {
		return "", "", fmt.Errorf("no client_id in registration response")
	}
	return out.ClientID, out.ClientSecret, nil
}

func randString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)[:n]
}

func OpenBrowser(u string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", u).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	}
	return exec.Command("xdg-open", u).Start()
}
