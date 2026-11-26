// Command bside runs the B-Side music league server.
//
// Usage:
//
//	bside [serve] [flags]          run the server (default)
//	bside healthcheck [url]        exit 0 if the server is healthy (for Docker)
//	bside user create <name> [--admin]
//	bside user set-password <name>
//	bside user promote <name>
//	bside version
//
// The user subcommands read the password from BSIDE_PASSWORD or stdin and
// use the same database settings as serve.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // scratch images have no zoneinfo

	"github.com/FizzyGalacticus/bside/internal/accounts"
	"github.com/FizzyGalacticus/bside/internal/config"
	"github.com/FizzyGalacticus/bside/internal/httpapi"
	"github.com/FizzyGalacticus/bside/internal/leagues"
	"github.com/FizzyGalacticus/bside/internal/music"
	"github.com/FizzyGalacticus/bside/internal/notify"
	"github.com/FizzyGalacticus/bside/internal/sso"
	"github.com/FizzyGalacticus/bside/internal/store"
	"github.com/FizzyGalacticus/bside/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		return serve(args)
	case "healthcheck":
		return healthcheck(args)
	case "user":
		return userCmd(args)
	case "version":
		fmt.Println(version)
		return nil
	}
	return fmt.Errorf("unknown command %q (try serve, healthcheck, user or version)", cmd)
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(level)); err != nil {
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
}

func openDB(ctx context.Context, cfg *config.Config) (*store.DB, error) {
	var db *store.DB
	var err error
	// Databases started alongside us (docker compose) may not be ready yet.
	for attempt := range 15 {
		if db, err = store.Open(ctx, cfg.DBDriver, cfg.DBDSN); err == nil {
			break
		}
		if attempt == 14 || cfg.DBDriver == store.SQLite {
			return nil, err
		}
		time.Sleep(2 * time.Second)
	}
	if err := db.Migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func serve(args []string) error {
	cfg, err := config.Parse(args)
	if err != nil {
		return err
	}
	log := newLogger(cfg.LogLevel)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := openDB(ctx, cfg)
	if err != nil {
		return err
	}
	defer db.Close()

	acc := accounts.NewService(db)
	if cfg.AdminUsername != "" {
		if err := acc.EnsureSuperuser(ctx, cfg.AdminUsername, cfg.AdminPassword); err != nil {
			return fmt.Errorf("bootstrap superuser: %w", err)
		}
		log.Info("superuser ensured", "username", cfg.AdminUsername)
	}
	nt, err := notify.NewService(ctx, db, cfg.PushSubject, log)
	if err != nil {
		return err
	}
	reg := music.NewRegistry()
	lg := leagues.NewService(db, reg, nt, log)
	providers := sso.NewProviders(cfg.SSO, nil)
	for _, p := range providers {
		log.Info("sign-in provider enabled", "provider", p.ID(), "callback", cfg.BaseURL+"/api/auth/oauth/"+p.ID()+"/callback")
	}
	srv, err := httpapi.New(ctx, httpapi.Config{BaseURL: cfg.BaseURL, Version: version}, db, acc, lg, nt, reg, providers, web.Static(), log)
	if err != nil {
		return err
	}

	go lg.Run(ctx, cfg.TickInterval)
	go housekeeping(ctx, acc, nt, log)

	httpSrv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- httpSrv.ListenAndServe() }()
	log.Info("bside listening", "addr", cfg.Addr, "db", cfg.DBDriver, "version", version)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err = httpSrv.Shutdown(shutdownCtx)
	nt.Wait()
	return err
}

func housekeeping(ctx context.Context, acc *accounts.Service, nt *notify.Service, log *slog.Logger) {
	t := time.NewTicker(6 * time.Hour)
	defer t.Stop()
	for {
		if err := acc.PurgeExpiredSessions(ctx); err != nil && ctx.Err() == nil {
			log.Warn("purge sessions", "err", err)
		}
		if err := nt.Prune(ctx, 90*24*time.Hour); err != nil && ctx.Err() == nil {
			log.Warn("prune notifications", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func healthcheck(args []string) error {
	target := "http://127.0.0.1:8080/healthz"
	if addr := os.Getenv("BSIDE_ADDR"); addr != "" {
		if strings.HasPrefix(addr, ":") {
			addr = "127.0.0.1" + addr
		}
		target = "http://" + addr + "/healthz"
	}
	if len(args) > 0 {
		target = args[0]
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(target)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unhealthy: %s", resp.Status)
	}
	return nil
}

func readPassword() (string, error) {
	if pw := os.Getenv("BSIDE_PASSWORD"); pw != "" {
		return pw, nil
	}
	fmt.Fprint(os.Stderr, "password: ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("no password given (set BSIDE_PASSWORD or pipe it on stdin)")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func userCmd(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: bside user <create|set-password|promote> <username> [--admin]")
	}
	action, username := args[0], args[1]
	cfg, err := config.Parse(nil)
	if err != nil {
		return err
	}
	ctx := context.Background()
	db, err := openDB(ctx, cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	acc := accounts.NewService(db)

	switch action {
	case "create":
		pw, err := readPassword()
		if err != nil {
			return err
		}
		admin := len(args) > 2 && args[2] == "--admin"
		u, err := acc.Create(ctx, username, "", pw, admin)
		if err != nil {
			return err
		}
		fmt.Printf("created %s (superuser: %v)\n", u.Username, u.IsAdmin)
	case "set-password":
		u, err := acc.GetByUsername(ctx, username)
		if err != nil {
			return fmt.Errorf("user %q: %w", username, err)
		}
		pw, err := readPassword()
		if err != nil {
			return err
		}
		if err := acc.SetPassword(ctx, u.ID, pw); err != nil {
			return err
		}
		if err := acc.RevokeSessions(ctx, u.ID); err != nil {
			return err
		}
		fmt.Printf("password updated for %s\n", u.Username)
	case "promote":
		u, err := acc.GetByUsername(ctx, username)
		if err != nil {
			return fmt.Errorf("user %q: %w", username, err)
		}
		if _, err := acc.AdminEdit(ctx, 0, u.ID, accounts.AdminUpdate{IsAdmin: new(true), Disabled: new(false)}); err != nil {
			return err
		}
		fmt.Printf("%s is now a superuser\n", u.Username)
	default:
		return fmt.Errorf("unknown user action %q", action)
	}
	return nil
}
