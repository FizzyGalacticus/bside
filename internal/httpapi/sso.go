package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/FizzyGalacticus/bside/internal/accounts"
	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/sso"
	"github.com/FizzyGalacticus/bside/internal/store"
)

const (
	flowCookie    = "bs_oauth"
	pendingCookie = "bs_pending"
	flowTTL       = 10 * time.Minute
	pendingTTL    = 15 * time.Minute

	settingSigningKey       = "cookie_signing_key"
	settingDisabledProvider = "sso_disabled"
)

// flowState is kept in a signed cookie between /start and /callback.
type flowState struct {
	Provider string `json:"p"`
	State    string `json:"s"`
	Verifier string `json:"v"`
	Nonce    string `json:"n"`
	Mode     string `json:"m"` // "login" or "link"
	UserID   int64  `json:"u,omitempty"`
	Next     string `json:"x,omitempty"`
}

func loadSigningKey(ctx context.Context, db *store.DB) ([]byte, error) {
	v, err := db.GetSetting(ctx, settingSigningKey)
	if err == nil {
		return base64.RawStdEncoding.DecodeString(v)
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return key, db.SetSetting(ctx, settingSigningKey, base64.RawStdEncoding.EncodeToString(key))
}

// enabledProviders lists configured providers the superuser hasn't turned off.
func (s *Server) enabledProviders(ctx context.Context) []sso.Provider {
	off := s.disabledProviders(ctx)
	var out []sso.Provider
	for _, p := range s.providers {
		if !slices.Contains(off, p.ID()) {
			out = append(out, p)
		}
	}
	return out
}

func (s *Server) disabledProviders(ctx context.Context) []string {
	v, _ := s.db.GetSetting(ctx, settingDisabledProvider)
	return strings.FieldsFunc(v, func(r rune) bool { return r == ',' })
}

func (s *Server) provider(ctx context.Context, id string) sso.Provider {
	for _, p := range s.enabledProviders(ctx) {
		if p.ID() == id {
			return p
		}
	}
	return nil
}

func providerInfos(ps []sso.Provider) []sso.ProviderInfo {
	out := []sso.ProviderInfo{}
	for _, p := range ps {
		out = append(out, sso.ProviderInfo{ID: p.ID(), Name: p.Name()})
	}
	return out
}

func (s *Server) providerName(id string) string {
	for _, p := range s.providers {
		if p.ID() == id {
			return p.Name()
		}
	}
	return id
}

func (s *Server) setCookie(w http.ResponseWriter, r *http.Request, name, value, path string, ttl time.Duration) {
	c := &http.Cookie{Name: name, Value: value, Path: path, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secureCookies(r)}
	if ttl > 0 {
		c.MaxAge = int(ttl.Seconds())
	} else {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

// safeNext only allows in-app hash routes, preventing open redirects.
func safeNext(next string) string {
	if strings.HasPrefix(next, "#/") && !strings.ContainsAny(next, "\r\n") {
		return next
	}
	return "#/"
}

// finish redirects back into the app with an optional message for a toast.
func finish(w http.ResponseWriter, r *http.Request, hash, key, msg string) {
	target := "/"
	if msg != "" {
		target += "?" + key + "=" + url.QueryEscape(msg)
	}
	http.Redirect(w, r, target+hash, http.StatusFound)
}

// oauthStart sends the browser to the provider. mode=link connects the
// provider to the signed-in account instead of signing in.
func (s *Server) oauthStart(w http.ResponseWriter, r *http.Request) {
	mode := r.URL.Query().Get("mode")
	back := "#/login"
	if mode == "link" {
		back = "#/settings"
	}
	if !s.limiter.allow("oauth:" + clientIP(r)) {
		finish(w, r, back, "auth_error", "Too many sign-in attempts. Try again in a minute.")
		return
	}
	p := s.provider(r.Context(), r.PathValue("provider"))
	if p == nil {
		finish(w, r, back, "auth_error", "That sign-in option isn't available.")
		return
	}
	st := flowState{
		Provider: p.ID(), State: sso.RandomString(), Verifier: oauth2.GenerateVerifier(), Nonce: sso.RandomString(),
		Mode: "login", Next: safeNext(r.URL.Query().Get("next")),
	}
	if mode == "link" {
		u := s.currentUser(r)
		if u == nil {
			finish(w, r, "#/login", "auth_error", "Sign in first, then connect your account from Settings.")
			return
		}
		st.Mode, st.UserID = "link", u.ID
	}
	authURL, err := p.AuthURL(r.Context(), st.State, st.Verifier, st.Nonce)
	if err != nil {
		s.log.Error("sso start", "provider", p.ID(), "err", err)
		finish(w, r, back, "auth_error", "Couldn't reach "+p.Name()+". Try again later.")
		return
	}
	sealed, err := s.signer.Seal(st, flowTTL)
	if err != nil {
		s.handleError(w, r, err)
		return
	}
	s.setCookie(w, r, flowCookie, sealed, "/api/auth/oauth/", flowTTL)
	http.Redirect(w, r, authURL, http.StatusFound)
}

// oauthCallback completes sign-in, account linking, or starts sign-up.
func (s *Server) oauthCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var st flowState
	c, err := r.Cookie(flowCookie)
	s.setCookie(w, r, flowCookie, "", "/api/auth/oauth/", 0)
	if err != nil || s.signer.Open(c.Value, &st) != nil {
		finish(w, r, "#/login", "auth_error", "Your sign-in took too long or was started in another browser. Please try again.")
		return
	}
	back := "#/login"
	if st.Mode == "link" {
		back = "#/settings"
	}
	q := r.URL.Query()
	p := s.provider(ctx, r.PathValue("provider"))
	switch {
	case q.Get("error") != "":
		finish(w, r, back, "auth_error", "Sign-in was cancelled.")
		return
	case p == nil || p.ID() != st.Provider || q.Get("state") == "" || q.Get("state") != st.State:
		finish(w, r, back, "auth_error", "That sign-in attempt didn't match. Please try again.")
		return
	}
	ident, err := p.Exchange(ctx, q.Get("code"), st.Verifier, st.Nonce)
	if err != nil {
		s.log.Warn("sso exchange", "provider", p.ID(), "err", err)
		finish(w, r, back, "auth_error", "Couldn't sign in with "+p.Name()+". Please try again.")
		return
	}
	ext := accounts.ExternalLogin{Provider: ident.Provider, Subject: ident.Subject, Email: ident.Email, Name: ident.Name}

	if st.Mode == "link" {
		u := s.currentUser(r)
		if u == nil || u.ID != st.UserID {
			finish(w, r, "#/login", "auth_error", "Your session changed during sign-in. Please try again.")
			return
		}
		if err := s.accounts.Link(ctx, u.ID, ext); err != nil {
			finish(w, r, back, "auth_error", userMessage(err))
			return
		}
		finish(w, r, back, "auth_notice", p.Name()+" is now connected. You can use it to sign in.")
		return
	}

	u, err := s.accounts.UserByLogin(ctx, ext)
	switch {
	case err == nil:
		if err := s.issueSession(w, r, u); err != nil {
			s.handleError(w, r, err)
			return
		}
		finish(w, r, st.Next, "", "")
		return
	case !errors.Is(err, store.ErrNotFound):
		finish(w, r, back, "auth_error", userMessage(err))
		return
	}
	if !s.accounts.SignupsOpen(ctx) && !s.accounts.FirstRun(ctx) {
		finish(w, r, back, "auth_error", "No B-Side account is connected to that "+p.Name()+
			" account. Sign in another way and connect it from Settings, or ask an admin for an account.")
		return
	}
	sealed, err := s.signer.Seal(ident, pendingTTL)
	if err != nil {
		s.handleError(w, r, err)
		return
	}
	s.setCookie(w, r, pendingCookie, sealed, "/", pendingTTL)
	finish(w, r, "#/register", "", "")
}

func userMessage(err error) string {
	if e, ok := apperr.As(err); ok {
		return strings.ToUpper(e.Message[:1]) + e.Message[1:] + "."
	}
	return "Something went wrong. Please try again."
}

func (s *Server) pendingIdentity(r *http.Request) (*sso.Identity, bool) {
	c, err := r.Cookie(pendingCookie)
	if err != nil {
		return nil, false
	}
	var ident sso.Identity
	if s.signer.Open(c.Value, &ident) != nil {
		return nil, false
	}
	return &ident, true
}

// pendingSignup describes a provider sign-in waiting for a username.
func (s *Server) pendingSignup(r *http.Request, _ *accounts.User) (any, error) {
	ident, ok := s.pendingIdentity(r)
	if !ok {
		return map[string]bool{"pending": false}, nil
	}
	return map[string]any{
		"pending":           true,
		"provider":          ident.Provider,
		"providerName":      s.providerName(ident.Provider),
		"name":              ident.Name,
		"email":             ident.Email,
		"suggestedUsername": s.accounts.SuggestUsername(r.Context(), ident.Username, ident.Name, strings.Split(ident.Email, "@")[0]),
	}, nil
}

func (s *Server) cancelPending(r *http.Request, _ *accounts.User) (any, error) {
	s.setCookie(writerFrom(r), r, pendingCookie, "", "/", 0)
	return nil, nil
}

// completeSignup creates the account for a pending provider sign-in.
func (s *Server) completeSignup(r *http.Request, _ *accounts.User) (any, error) {
	ident, ok := s.pendingIdentity(r)
	if !ok {
		return nil, apperr.BadRequest("your sign-in expired; start again from the sign-in page")
	}
	var body struct {
		Username    string `json:"username"`
		DisplayName string `json:"displayName"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	u, err := s.accounts.RegisterWithLogin(r.Context(), body.Username, body.DisplayName, accounts.ExternalLogin{
		Provider: ident.Provider, Subject: ident.Subject, Email: ident.Email, Name: ident.Name,
	})
	if err != nil {
		return nil, err
	}
	w := writerFrom(r)
	s.setCookie(w, r, pendingCookie, "", "/", 0)
	if err := s.issueSession(w, r, u); err != nil {
		return nil, err
	}
	return u, nil
}

type loginView struct {
	accounts.LinkedLogin
	ProviderName string `json:"providerName"`
}

func (s *Server) loginViews(ls []accounts.LinkedLogin) []loginView {
	out := make([]loginView, len(ls))
	for i, l := range ls {
		out[i] = loginView{LinkedLogin: l, ProviderName: s.providerName(l.Provider)}
	}
	return out
}

func (s *Server) myLogins(r *http.Request, u *accounts.User) (any, error) {
	ls, err := s.accounts.Logins(r.Context(), u.ID)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"logins":    s.loginViews(ls),
		"available": providerInfos(s.enabledProviders(r.Context())),
	}, nil
}

func (s *Server) unlinkMine(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.accounts.Unlink(r.Context(), u.ID, id, false)
}

func (s *Server) adminUserLogins(r *http.Request, _ *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	ls, err := s.accounts.Logins(r.Context(), id)
	if err != nil {
		return nil, err
	}
	return s.loginViews(ls), nil
}

func (s *Server) adminUnlink(r *http.Request, _ *accounts.User) (any, error) {
	uid, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	lid, err := pathID(r, "loginId")
	if err != nil {
		return nil, err
	}
	return nil, s.accounts.Unlink(r.Context(), uid, lid, true)
}

// issueSession signs the user in by setting the session cookie.
func (s *Server) issueSession(w http.ResponseWriter, r *http.Request, u *accounts.User) error {
	token, expires, err := s.accounts.CreateSession(r.Context(), u.ID)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", Expires: expires,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secureCookies(r),
	})
	return nil
}
