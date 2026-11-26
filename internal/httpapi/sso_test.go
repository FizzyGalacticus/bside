package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FizzyGalacticus/bside/internal/accounts"
	"github.com/FizzyGalacticus/bside/internal/leagues"
	"github.com/FizzyGalacticus/bside/internal/music"
	"github.com/FizzyGalacticus/bside/internal/notify"
	"github.com/FizzyGalacticus/bside/internal/sso"
	"github.com/FizzyGalacticus/bside/internal/store"
	"github.com/FizzyGalacticus/bside/web"
)

// fakeIdP is a minimal OpenID Connect provider.
type fakeIdP struct {
	*httptest.Server
	mu    sync.Mutex
	codes map[string]pendingCode
}

type pendingCode struct{ nonce, challenge, sub string }

func newFakeIdP(t *testing.T) *fakeIdP {
	idp := &fakeIdP{codes: map[string]pendingCode{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 idp.URL,
			"authorization_endpoint": idp.URL + "/authorize",
			"token_endpoint":         idp.URL + "/token",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		idp.mu.Lock()
		pc, ok := idp.codes[r.Form.Get("code")]
		delete(idp.codes, r.Form.Get("code"))
		idp.mu.Unlock()
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != pc.challenge {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		claims, _ := json.Marshal(map[string]any{
			"iss": idp.URL, "aud": "bside-test", "sub": pc.sub, "exp": time.Now().Add(time.Hour).Unix(),
			"nonce": pc.nonce, "email": pc.sub + "@example.com", "email_verified": true,
			"name": "Alice Example", "preferred_username": pc.sub,
		})
		idToken := "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": idToken, "expires_in": 3600})
	})
	idp.Server = httptest.NewServer(mux)
	t.Cleanup(idp.Close)
	return idp
}

// authorize simulates the user approving the sign-in at the provider.
func (idp *fakeIdP) authorize(t *testing.T, authURL, sub string) (callback string) {
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	code := sso.RandomString()
	idp.mu.Lock()
	idp.codes[code] = pendingCode{nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), sub: sub}
	idp.mu.Unlock()
	return q.Get("redirect_uri") + "?code=" + code + "&state=" + url.QueryEscape(q.Get("state"))
}

type testClient struct {
	t    *testing.T
	base string
	c    *http.Client
}

func newClient(t *testing.T, base string) *testClient {
	jar, _ := cookiejar.New(nil)
	return &testClient{t: t, base: base, c: &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (tc *testClient) do(method, path string, body any) (*http.Response, map[string]any) {
	tc.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	target := path
	if strings.HasPrefix(path, "/") {
		target = tc.base + path
	}
	req, _ := http.NewRequest(method, target, rd)
	req.Header.Set(csrfHeader, "1")
	resp, err := tc.c.Do(req)
	if err != nil {
		tc.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

// signIn runs start -> provider -> callback and returns the final redirect.
func (tc *testClient) signIn(idp *fakeIdP, sub, mode string) string {
	tc.t.Helper()
	resp, _ := tc.do("GET", "/api/auth/oauth/oidc/start?mode="+mode+"&next=%23%2Fl%2F1", nil)
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), idp.URL) {
		tc.t.Fatalf("start: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, _ = tc.do("GET", idp.authorize(tc.t, resp.Header.Get("Location"), sub), nil)
	return resp.Header.Get("Location")
}

func TestOIDCSignInFlow(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := store.Open(ctx, store.SQLite, filepath.Join(t.TempDir(), "sso.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	idp := newFakeIdP(t)

	var handler http.Handler
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	defer app.Close()

	acc := accounts.NewService(db)
	nt, err := notify.NewService(ctx, db, "mailto:test@example.com", log)
	if err != nil {
		t.Fatal(err)
	}
	reg := music.NewRegistry()
	providers := sso.NewProviders(sso.Config{
		BaseURL: app.URL, OIDCIssuer: idp.URL, OIDCClientID: "bside-test", OIDCClientSecret: "secret", OIDCName: "Test SSO",
	}, nil)
	srv, err := New(ctx, Config{BaseURL: app.URL}, db, acc, leagues.NewService(db, reg, nt, log), nt, reg, providers, web.Static(), log)
	if err != nil {
		t.Fatal(err)
	}
	handler = srv.Handler()

	alice := newClient(t, app.URL)
	_, cfg := alice.do("GET", "/api/config", nil)
	if ps, _ := cfg["loginProviders"].([]any); len(ps) != 1 {
		t.Fatalf("expected one provider in config, got %v", cfg["loginProviders"])
	}

	// First sign-in: no account yet, so the user picks a username.
	if loc := alice.signIn(idp, "alice", "login"); loc != "/#/register" {
		t.Fatalf("expected sign-up redirect, got %q", loc)
	}
	_, pending := alice.do("GET", "/api/auth/oauth/pending", nil)
	if pending["pending"] != true || pending["suggestedUsername"] != "alice" || pending["providerName"] != "Test SSO" {
		t.Fatalf("unexpected pending signup %v", pending)
	}
	resp, me := alice.do("POST", "/api/auth/oauth/complete", map[string]string{"username": "alice", "displayName": "Alice"})
	if resp.StatusCode != http.StatusOK || me["isAdmin"] != true || me["hasPassword"] != false {
		t.Fatalf("complete signup: %d %v", resp.StatusCode, me)
	}

	// The only login can't be removed.
	_, logins := alice.do("GET", "/api/me/logins", nil)
	list, _ := logins["logins"].([]any)
	if len(list) != 1 {
		t.Fatalf("expected one linked login, got %v", logins)
	}
	loginID := int(list[0].(map[string]any)["id"].(float64))
	if resp, _ := alice.do("DELETE", "/api/me/logins/"+strconv.Itoa(loginID), nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("removing the last login should be refused, got %d", resp.StatusCode)
	}

	// Signing in again goes straight in, to the requested page.
	alice.do("POST", "/api/auth/logout", nil)
	if loc := alice.signIn(idp, "alice", "login"); loc != "/#/l/1" {
		t.Fatalf("expected sign-in redirect to #/l/1, got %q", loc)
	}
	if resp, _ := alice.do("GET", "/api/me", nil); resp.StatusCode != http.StatusOK {
		t.Fatal("should be signed in")
	}

	// A forged state is rejected.
	resp, _ = alice.do("GET", "/api/auth/oauth/oidc/start", nil)
	cb := idp.authorize(t, resp.Header.Get("Location"), "alice")
	resp, _ = alice.do("GET", strings.Replace(cb, "state=", "state=x", 1), nil)
	if !strings.Contains(resp.Header.Get("Location"), "auth_error") {
		t.Fatalf("forged state should fail, got %q", resp.Header.Get("Location"))
	}

	// With sign-ups closed, unknown identities are turned away.
	if err := acc.SetSignupsOpen(ctx, false); err != nil {
		t.Fatal(err)
	}
	bob := newClient(t, app.URL)
	if loc := bob.signIn(idp, "bob", "login"); !strings.Contains(loc, "auth_error") {
		t.Fatalf("closed sign-ups should refuse new identities, got %q", loc)
	}

	// Linking: an existing password user connects the provider.
	if _, err := acc.Create(ctx, "carol", "", "password123", false); err != nil {
		t.Fatal(err)
	}
	carol := newClient(t, app.URL)
	if resp, _ := carol.do("POST", "/api/auth/login", map[string]string{"username": "carol", "password": "password123"}); resp.StatusCode != http.StatusOK {
		t.Fatal("carol login failed")
	}
	if loc := carol.signIn(idp, "carol-sso", "link"); !strings.Contains(loc, "auth_notice") {
		t.Fatalf("link should succeed, got %q", loc)
	}
	// Linking an identity that belongs to someone else fails.
	if loc := carol.signIn(idp, "alice", "link"); !strings.Contains(loc, "auth_error") {
		t.Fatalf("linking alice's identity should fail, got %q", loc)
	}
	carol.do("POST", "/api/auth/logout", nil)
	if loc := carol.signIn(idp, "carol-sso", "login"); loc != "/#/l/1" {
		t.Fatalf("carol should sign in with the linked provider, got %q", loc)
	}

	// Password sign-in can be turned off for non-superusers.
	if err := acc.SetPasswordLoginAllowed(ctx, false); err != nil {
		t.Fatal(err)
	}
	if resp, _ := newClient(t, app.URL).do("POST", "/api/auth/login", map[string]string{"username": "carol", "password": "password123"}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("password login should be refused, got %d", resp.StatusCode)
	}
}
