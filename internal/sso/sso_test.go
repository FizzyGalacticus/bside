package sso

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestDiscordExchange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/oauth2/token":
			_ = r.ParseForm()
			if r.Form.Get("code") != "good" || r.Form.Get("code_verifier") == "" || r.Form.Get("client_secret") != "sec" {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"tok","token_type":"Bearer"}`))
		case "/users/@me":
			if r.Header.Get("Authorization") != "Bearer tok" {
				http.Error(w, "nope", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"id":"123","username":"dj_kat","global_name":"Kat","email":"kat@example.com","verified":true}`))
		}
	}))
	defer srv.Close()
	old := discordAPI
	discordAPI = srv.URL
	defer func() { discordAPI = old }()

	ps := NewProviders(Config{BaseURL: "https://bside.test", DiscordClientID: "id", DiscordClientSecret: "sec"}, srv.Client())
	if len(ps) != 1 || ps[0].ID() != "discord" {
		t.Fatalf("expected discord provider, got %v", ps)
	}
	authURL, _ := ps[0].AuthURL(context.Background(), "st", "verifier-verifier-verifier-verifier-verifier", "")
	u, _ := url.Parse(authURL)
	if u.Query().Get("redirect_uri") != "https://bside.test/api/auth/oauth/discord/callback" || u.Query().Get("code_challenge") == "" {
		t.Fatalf("bad auth URL %s", authURL)
	}
	id, err := ps[0].Exchange(context.Background(), "good", "verifier-verifier-verifier-verifier-verifier", "")
	if err != nil {
		t.Fatal(err)
	}
	if id.Subject != "123" || id.Name != "Kat" || id.Username != "dj_kat" || !id.EmailVerified {
		t.Fatalf("unexpected identity %+v", id)
	}
}

func TestSigner(t *testing.T) {
	s := NewSigner([]byte("0123456789abcdef0123456789abcdef"))
	sealed, err := s.Seal(map[string]string{"a": "b"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := s.Open(sealed, &out); err != nil || out["a"] != "b" {
		t.Fatalf("open: %v %v", out, err)
	}
	tampered := strings.Replace(sealed, sealed[:4], "eyJh", 1) + "x"
	if s.Open(tampered, &out) == nil {
		t.Fatal("tampered value should fail")
	}
	expired, _ := s.Seal("x", -time.Second)
	if s.Open(expired, new(string)) == nil {
		t.Fatal("expired value should fail")
	}
	if NewSigner([]byte("another key another key another k")).Open(sealed, &out) == nil {
		t.Fatal("other keys must not open it")
	}
}

func TestIDTokenAudience(t *testing.T) {
	payload, _ := json.Marshal(map[string]any{"aud": []string{"x", "bside"}, "email_verified": "true"})
	c, err := parseIDToken("h." + strings.TrimRight(b64(payload), "=") + ".s")
	if err != nil {
		t.Fatal(err)
	}
	if aud := c.audiences(); len(aud) != 2 || aud[1] != "bside" || !c.verified() {
		t.Fatalf("unexpected claims %+v", c)
	}
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
