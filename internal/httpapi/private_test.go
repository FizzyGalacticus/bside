package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/FizzyGalacticus/bside/internal/accounts"
	"github.com/FizzyGalacticus/bside/internal/leagues"
	"github.com/FizzyGalacticus/bside/internal/music"
	"github.com/FizzyGalacticus/bside/internal/notify"
	"github.com/FizzyGalacticus/bside/internal/store"
	"github.com/FizzyGalacticus/bside/web"
)

func newTestServer(t *testing.T) (*httptest.Server, *accounts.Service, *notify.Service) {
	t.Helper()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	acc := accounts.NewService(db)
	nt, err := notify.NewService(ctx, db, "mailto:test@example.com", log)
	if err != nil {
		t.Fatal(err)
	}
	reg := music.NewRegistry()
	srv, err := New(ctx, Config{}, db, acc, leagues.NewService(db, reg, nt, log), nt, reg, nil, web.Static(), log)
	if err != nil {
		t.Fatal(err)
	}
	app := httptest.NewServer(srv.Handler())
	t.Cleanup(app.Close)
	return app, acc, nt
}

func login(t *testing.T, base, username string) *testClient {
	t.Helper()
	c := newClient(t, base)
	if resp, _ := c.do("POST", "/api/auth/login", map[string]string{"username": username, "password": "password123"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("login %s: %d", username, resp.StatusCode)
	}
	return c
}

func TestPrivateUsers(t *testing.T) {
	ctx := context.Background()
	app, acc, nt := newTestServer(t)
	for i, name := range []string{"boss", "hostess", "quietkat", "loudkat"} {
		if _, err := acc.Create(ctx, name, "", "password123", i == 0); err != nil {
			t.Fatal(err)
		}
	}
	quiet := login(t, app.URL, "quietkat")
	if resp, me := quiet.do("PATCH", "/api/me", map[string]bool{"private": true}); resp.StatusCode != http.StatusOK || me["private"] != true {
		t.Fatalf("turning private on failed: %d %v", resp.StatusCode, me)
	}

	host := login(t, app.URL, "hostess")
	resp, err := host.c.Get(app.URL + "/api/users?q=kat")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "loudkat") || strings.Contains(string(body), "quietkat") {
		t.Fatalf("search should show loudkat but not the private quietkat: %s", body)
	}

	// Inviting by exact username still works and notifies them.
	_, league := host.do("POST", "/api/leagues", map[string]any{"name": "Hush"})
	id := int(league["id"].(float64))
	if resp, _ := host.do("POST", "/api/leagues/"+strconv.Itoa(id)+"/invites", map[string]string{"username": "quietkat"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("inviting a private user by username should work, got %d", resp.StatusCode)
	}
	u, err := acc.GetByUsername(ctx, "quietkat")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		items, _, err := nt.List(ctx, u.ID, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) > 0 && strings.Contains(items[0].Title, "invited") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("private user should get the invite notification, got %+v", items)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// The superuser's admin list still includes private users.
	boss := login(t, app.URL, "boss")
	resp, err = boss.c.Get(app.URL + "/api/admin/users?q=kat")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "quietkat") {
		t.Fatalf("admins should still see private users: %s", body)
	}
}
