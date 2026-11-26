// Package config reads settings from flags and BSIDE_* environment
// variables (flags win).
package config

import (
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/FizzyGalacticus/bside/internal/sso"
	"github.com/FizzyGalacticus/bside/internal/store"
)

// Config is the runtime configuration.
type Config struct {
	Addr          string
	DBDriver      store.Dialect
	DBDSN         string
	BaseURL       string
	PushSubject   string
	AdminUsername string
	AdminPassword string
	LogLevel      string
	TickInterval  time.Duration
	SSO           sso.Config
}

func env(name, def string) string {
	if v, ok := os.LookupEnv("BSIDE_" + name); ok {
		return v
	}
	return def
}

// Parse reads configuration for the serve command.
func Parse(args []string) (*Config, error) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	c := &Config{}
	var driver string
	fs.StringVar(&c.Addr, "addr", env("ADDR", ":8080"), "listen address (BSIDE_ADDR)")
	fs.StringVar(&driver, "db-driver", env("DB_DRIVER", "sqlite"), "sqlite, postgres or mysql (BSIDE_DB_DRIVER)")
	fs.StringVar(&c.DBDSN, "db-dsn", env("DB_DSN", ""), "database connection string; for sqlite a file path (BSIDE_DB_DSN)")
	fs.StringVar(&c.BaseURL, "base-url", env("BASE_URL", ""), "public URL, e.g. https://bside.example.com (BSIDE_BASE_URL)")
	fs.StringVar(&c.PushSubject, "push-subject", env("PUSH_SUBJECT", ""), "contact for push services, mailto: or https: (BSIDE_PUSH_SUBJECT)")
	fs.StringVar(&c.AdminUsername, "admin-username", env("ADMIN_USERNAME", ""), "ensure this superuser exists at startup (BSIDE_ADMIN_USERNAME)")
	fs.StringVar(&c.AdminPassword, "admin-password", env("ADMIN_PASSWORD", ""), "password for the bootstrap superuser (BSIDE_ADMIN_PASSWORD)")
	fs.StringVar(&c.LogLevel, "log-level", env("LOG_LEVEL", "info"), "debug, info, warn or error (BSIDE_LOG_LEVEL)")
	fs.DurationVar(&c.TickInterval, "tick", 30*time.Second, "how often round deadlines are checked")
	var oidcScopes string
	fs.StringVar(&c.SSO.GoogleClientID, "google-client-id", env("GOOGLE_CLIENT_ID", ""), "Google OAuth client ID (BSIDE_GOOGLE_CLIENT_ID)")
	fs.StringVar(&c.SSO.GoogleClientSecret, "google-client-secret", env("GOOGLE_CLIENT_SECRET", ""), "Google OAuth client secret (BSIDE_GOOGLE_CLIENT_SECRET)")
	fs.StringVar(&c.SSO.DiscordClientID, "discord-client-id", env("DISCORD_CLIENT_ID", ""), "Discord OAuth client ID (BSIDE_DISCORD_CLIENT_ID)")
	fs.StringVar(&c.SSO.DiscordClientSecret, "discord-client-secret", env("DISCORD_CLIENT_SECRET", ""), "Discord OAuth client secret (BSIDE_DISCORD_CLIENT_SECRET)")
	fs.StringVar(&c.SSO.OIDCIssuer, "oidc-issuer", env("OIDC_ISSUER", ""), "OpenID Connect issuer URL (BSIDE_OIDC_ISSUER)")
	fs.StringVar(&c.SSO.OIDCClientID, "oidc-client-id", env("OIDC_CLIENT_ID", ""), "OpenID Connect client ID (BSIDE_OIDC_CLIENT_ID)")
	fs.StringVar(&c.SSO.OIDCClientSecret, "oidc-client-secret", env("OIDC_CLIENT_SECRET", ""), "OpenID Connect client secret (BSIDE_OIDC_CLIENT_SECRET)")
	fs.StringVar(&c.SSO.OIDCName, "oidc-name", env("OIDC_NAME", ""), "button label for the OpenID Connect provider (BSIDE_OIDC_NAME)")
	fs.StringVar(&oidcScopes, "oidc-scopes", env("OIDC_SCOPES", "openid profile email"), "space-separated OpenID Connect scopes (BSIDE_OIDC_SCOPES)")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	var err error
	if c.DBDriver, err = store.ParseDialect(driver); err != nil {
		return nil, err
	}
	if c.DBDriver == store.SQLite && c.DBDSN == "" {
		c.DBDSN = "bside.db"
	}
	if c.DBDSN == "" {
		return nil, fmt.Errorf("BSIDE_DB_DSN is required for %s", c.DBDriver)
	}
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
	if c.BaseURL != "" {
		if u, err := url.Parse(c.BaseURL); err != nil || u.Host == "" {
			return nil, fmt.Errorf("invalid base URL %q", c.BaseURL)
		}
	}
	if c.PushSubject == "" {
		c.PushSubject = "mailto:admin@example.com"
		if strings.HasPrefix(c.BaseURL, "https://") {
			c.PushSubject = c.BaseURL
		}
	}
	if (c.AdminUsername == "") != (c.AdminPassword == "") {
		return nil, fmt.Errorf("set both BSIDE_ADMIN_USERNAME and BSIDE_ADMIN_PASSWORD, or neither")
	}
	c.SSO.BaseURL = c.BaseURL
	c.SSO.OIDCScopes = strings.Fields(oidcScopes)
	if err := validateSSO(c.SSO); err != nil {
		return nil, err
	}
	return c, nil
}

func validateSSO(c sso.Config) error {
	pairs := []struct{ name, id, secret string }{
		{"GOOGLE", c.GoogleClientID, c.GoogleClientSecret},
		{"DISCORD", c.DiscordClientID, c.DiscordClientSecret},
		{"OIDC", c.OIDCClientID, c.OIDCClientSecret},
	}
	for _, p := range pairs {
		if (p.id == "") != (p.secret == "") {
			return fmt.Errorf("set both BSIDE_%s_CLIENT_ID and BSIDE_%s_CLIENT_SECRET, or neither", p.name, p.name)
		}
	}
	if (c.OIDCClientID == "") != (c.OIDCIssuer == "") {
		return fmt.Errorf("BSIDE_OIDC_ISSUER and BSIDE_OIDC_CLIENT_ID go together")
	}
	if c.Any() && c.BaseURL == "" {
		return fmt.Errorf("sign-in providers need BSIDE_BASE_URL so they can redirect back to bside")
	}
	return nil
}
