// Package sso implements "Sign in with..." using OAuth 2.0 / OpenID Connect:
// Google, Discord and any generic OpenID Connect provider.
package sso

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

// Identity is who the provider says the user is.
type Identity struct {
	Provider      string `json:"provider"`
	Subject       string `json:"subject"` // stable, provider-unique user id
	Email         string `json:"email"`
	EmailVerified bool   `json:"emailVerified"`
	Name          string `json:"name"`     // display name
	Username      string `json:"username"` // provider handle, used to suggest a username
}

// Provider is one sign-in option.
type Provider interface {
	// ID is the stable key used in URLs and stored with linked logins.
	ID() string
	// Name is shown on buttons ("Continue with Google").
	Name() string
	// AuthURL is where the browser goes to sign in.
	AuthURL(ctx context.Context, state, verifier, nonce string) (string, error)
	// Exchange trades the callback code for the user's identity.
	Exchange(ctx context.Context, code, verifier, nonce string) (*Identity, error)
}

// ProviderInfo is the public description of a provider for the UI.
type ProviderInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Config holds client credentials for each provider; providers with an
// empty client ID are disabled.
type Config struct {
	BaseURL string

	GoogleClientID     string
	GoogleClientSecret string

	DiscordClientID     string
	DiscordClientSecret string

	OIDCIssuer       string
	OIDCClientID     string
	OIDCClientSecret string
	OIDCName         string
	OIDCScopes       []string
}

// Any reports whether at least one provider is configured.
func (c Config) Any() bool {
	return c.GoogleClientID != "" || c.DiscordClientID != "" || c.OIDCClientID != ""
}

func (c Config) redirectURL(id string) string {
	return strings.TrimRight(c.BaseURL, "/") + "/api/auth/oauth/" + id + "/callback"
}

// NewProviders builds the configured providers, in button order.
func NewProviders(c Config, client *http.Client) []Provider {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	var out []Provider
	if c.GoogleClientID != "" {
		out = append(out, newOIDC("google", "Google", "https://accounts.google.com",
			c.GoogleClientID, c.GoogleClientSecret, c.redirectURL("google"), nil, client))
	}
	if c.DiscordClientID != "" {
		out = append(out, newDiscord(c.DiscordClientID, c.DiscordClientSecret, c.redirectURL("discord"), client))
	}
	if c.OIDCClientID != "" && c.OIDCIssuer != "" {
		name := c.OIDCName
		if name == "" {
			name = "Single sign-on"
		}
		out = append(out, newOIDC("oidc", name, c.OIDCIssuer, c.OIDCClientID, c.OIDCClientSecret,
			c.redirectURL("oidc"), c.OIDCScopes, client))
	}
	return out
}

// RandomString returns a URL-safe random token.
func RandomString() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// ---------- OpenID Connect (Google and generic) ----------

type oidcProvider struct {
	id, name, issuer string
	conf             oauth2.Config
	client           *http.Client

	mu        sync.Mutex
	discovery *discoveryDoc
	fetched   time.Time
}

type discoveryDoc struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserinfoEndpoint      string `json:"userinfo_endpoint"`
}

func newOIDC(id, name, issuer, clientID, secret, redirect string, scopes []string, client *http.Client) *oidcProvider {
	if len(scopes) == 0 {
		scopes = []string{"openid", "profile", "email"}
	}
	if !slices.Contains(scopes, "openid") {
		scopes = append([]string{"openid"}, scopes...)
	}
	return &oidcProvider{
		id: id, name: name, issuer: strings.TrimRight(issuer, "/"), client: client,
		conf: oauth2.Config{ClientID: clientID, ClientSecret: secret, RedirectURL: redirect, Scopes: scopes},
	}
}

var _ Provider = (*oidcProvider)(nil)

func (p *oidcProvider) ID() string   { return p.id }
func (p *oidcProvider) Name() string { return p.name }

// discover loads (and caches for an hour) the provider's endpoints.
func (p *oidcProvider) discover(ctx context.Context) (*discoveryDoc, oauth2.Config, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.discovery == nil || time.Since(p.fetched) > time.Hour {
		var doc discoveryDoc
		if err := getJSON(ctx, p.client, p.issuer+"/.well-known/openid-configuration", "", &doc); err != nil {
			return nil, oauth2.Config{}, fmt.Errorf("%s discovery: %w", p.name, err)
		}
		if strings.TrimRight(doc.Issuer, "/") != p.issuer {
			return nil, oauth2.Config{}, fmt.Errorf("%s discovery: issuer %q does not match configured %q", p.name, doc.Issuer, p.issuer)
		}
		p.discovery, p.fetched = &doc, time.Now()
	}
	conf := p.conf
	conf.Endpoint = oauth2.Endpoint{AuthURL: p.discovery.AuthorizationEndpoint, TokenURL: p.discovery.TokenEndpoint}
	return p.discovery, conf, nil
}

func (p *oidcProvider) AuthURL(ctx context.Context, state, verifier, nonce string) (string, error) {
	_, conf, err := p.discover(ctx)
	if err != nil {
		return "", err
	}
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("nonce", nonce)}
	if p.id == "google" {
		opts = append(opts, oauth2.SetAuthURLParam("prompt", "select_account"))
	}
	return conf.AuthCodeURL(state, opts...), nil
}

type idClaims struct {
	Issuer            string          `json:"iss"`
	Subject           string          `json:"sub"`
	Audience          json.RawMessage `json:"aud"`
	Expiry            int64           `json:"exp"`
	Nonce             string          `json:"nonce"`
	Email             string          `json:"email"`
	EmailVerified     any             `json:"email_verified"`
	Name              string          `json:"name"`
	GivenName         string          `json:"given_name"`
	PreferredUsername string          `json:"preferred_username"`
	Nickname          string          `json:"nickname"`
}

func (c *idClaims) audiences() []string {
	var one string
	if json.Unmarshal(c.Audience, &one) == nil {
		return []string{one}
	}
	var many []string
	_ = json.Unmarshal(c.Audience, &many)
	return many
}

// verified handles providers that send email_verified as a bool or a string.
func (c *idClaims) verified() bool {
	switch v := c.EmailVerified.(type) {
	case bool:
		return v
	case string:
		return v == "true"
	}
	return false
}

func (p *oidcProvider) Exchange(ctx context.Context, code, verifier, nonce string) (*Identity, error) {
	doc, conf, err := p.discover(ctx)
	if err != nil {
		return nil, err
	}
	tok, err := conf.Exchange(context.WithValue(ctx, oauth2.HTTPClient, p.client), code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, fmt.Errorf("%s token exchange: %w", p.name, err)
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return nil, fmt.Errorf("%s did not return an ID token", p.name)
	}
	claims, err := parseIDToken(raw)
	if err != nil {
		return nil, err
	}
	// The ID token came straight from the token endpoint over TLS, which
	// OpenID Connect Core 3.1.3.7 allows in place of a signature check. The
	// remaining claims must still be validated.
	switch {
	case strings.TrimRight(claims.Issuer, "/") != strings.TrimRight(doc.Issuer, "/"):
		return nil, errors.New("ID token issuer mismatch")
	case !slices.Contains(claims.audiences(), p.conf.ClientID):
		return nil, errors.New("ID token audience mismatch")
	case claims.Expiry < time.Now().Add(-time.Minute).Unix():
		return nil, errors.New("ID token expired")
	case claims.Nonce != nonce:
		return nil, errors.New("ID token nonce mismatch")
	case claims.Subject == "":
		return nil, errors.New("ID token has no subject")
	}
	if (claims.Email == "" || claims.Name == "") && doc.UserinfoEndpoint != "" {
		var info idClaims
		if err := getJSON(ctx, p.client, doc.UserinfoEndpoint, tok.AccessToken, &info); err == nil && info.Subject == claims.Subject {
			claims.Email = firstNonEmpty(claims.Email, info.Email)
			if claims.EmailVerified == nil {
				claims.EmailVerified = info.EmailVerified
			}
			claims.Name = firstNonEmpty(claims.Name, info.Name)
			claims.PreferredUsername = firstNonEmpty(claims.PreferredUsername, info.PreferredUsername)
			claims.GivenName = firstNonEmpty(claims.GivenName, info.GivenName)
		}
	}
	return &Identity{
		Provider:      p.id,
		Subject:       claims.Subject,
		Email:         claims.Email,
		EmailVerified: claims.verified(),
		Name:          firstNonEmpty(claims.Name, claims.GivenName, claims.PreferredUsername, claims.Nickname),
		Username:      firstNonEmpty(claims.PreferredUsername, claims.Nickname, localPart(claims.Email)),
	}, nil
}

func parseIDToken(raw string) (*idClaims, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, errors.New("malformed ID token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil, fmt.Errorf("malformed ID token: %w", err)
	}
	var c idClaims
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil, fmt.Errorf("malformed ID token: %w", err)
	}
	return &c, nil
}

// ---------- Discord ----------

type discordProvider struct {
	conf   oauth2.Config
	client *http.Client
}

var _ Provider = (*discordProvider)(nil)

// discordAPI can be overridden in tests.
var discordAPI = "https://discord.com/api"

func newDiscord(clientID, secret, redirect string, client *http.Client) *discordProvider {
	return &discordProvider{client: client, conf: oauth2.Config{
		ClientID: clientID, ClientSecret: secret, RedirectURL: redirect,
		Scopes: []string{"identify", "email"},
		Endpoint: oauth2.Endpoint{
			AuthURL:   "https://discord.com/oauth2/authorize",
			TokenURL:  discordAPI + "/oauth2/token",
			AuthStyle: oauth2.AuthStyleInParams,
		},
	}}
}

func (*discordProvider) ID() string   { return "discord" }
func (*discordProvider) Name() string { return "Discord" }

func (p *discordProvider) AuthURL(_ context.Context, state, verifier, _ string) (string, error) {
	return p.conf.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("prompt", "none")), nil
}

func (p *discordProvider) Exchange(ctx context.Context, code, verifier, _ string) (*Identity, error) {
	tok, err := p.conf.Exchange(context.WithValue(ctx, oauth2.HTTPClient, p.client), code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, fmt.Errorf("Discord token exchange: %w", err)
	}
	var me struct {
		ID         string `json:"id"`
		Username   string `json:"username"`
		GlobalName string `json:"global_name"`
		Email      string `json:"email"`
		Verified   bool   `json:"verified"`
	}
	if err := getJSON(ctx, p.client, discordAPI+"/users/@me", tok.AccessToken, &me); err != nil {
		return nil, fmt.Errorf("Discord profile: %w", err)
	}
	if me.ID == "" {
		return nil, errors.New("Discord returned no user id")
	}
	return &Identity{
		Provider: "discord", Subject: me.ID, Email: me.Email, EmailVerified: me.Verified,
		Name: firstNonEmpty(me.GlobalName, me.Username), Username: me.Username,
	}, nil
}

// ---------- helpers ----------

func getJSON(ctx context.Context, client *http.Client, url, bearer string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(dst)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func localPart(email string) string {
	user, _, _ := strings.Cut(email, "@")
	return user
}
