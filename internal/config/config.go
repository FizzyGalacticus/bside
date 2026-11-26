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
	return c, nil
}
