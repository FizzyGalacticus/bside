// Package httpapi exposes the JSON API and serves the embedded web UI.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/FizzyGalacticus/bside/internal/accounts"
	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/leagues"
	"github.com/FizzyGalacticus/bside/internal/music"
	"github.com/FizzyGalacticus/bside/internal/notify"
	"github.com/FizzyGalacticus/bside/internal/sso"
	"github.com/FizzyGalacticus/bside/internal/store"
)

const sessionCookie = "bs_session"

// csrfHeader must accompany every state-changing API request. Browsers can't
// attach custom headers cross-origin without a CORS preflight, which this
// server never approves, so this blocks cross-site request forgery.
const csrfHeader = "X-BSide"

// Config holds server options.
type Config struct {
	BaseURL string // public URL, e.g. https://bside.example.com
	Version string
}

// Server wires HTTP routes to the application services.
type Server struct {
	cfg       Config
	db        *store.DB
	accounts  *accounts.Service
	leagues   *leagues.Service
	notify    *notify.Service
	music     *music.Registry
	log       *slog.Logger
	static    *staticFiles
	limiter   *rateLimiter
	providers []sso.Provider
	signer    *sso.Signer
}

// New builds the HTTP server.
func New(ctx context.Context, cfg Config, db *store.DB, acc *accounts.Service, lg *leagues.Service, nt *notify.Service,
	reg *music.Registry, providers []sso.Provider, assets fs.FS, log *slog.Logger) (*Server, error) {
	static, err := loadStatic(assets)
	if err != nil {
		return nil, err
	}
	key, err := loadSigningKey(ctx, db)
	if err != nil {
		return nil, err
	}
	return &Server{
		cfg: cfg, db: db, accounts: acc, leagues: lg, notify: nt, music: reg, log: log,
		static:    static,
		limiter:   newRateLimiter(10, time.Minute),
		providers: providers,
		signer:    sso.NewSigner(key),
	}, nil
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /privacy", s.privacyPage)

	// Public
	mux.HandleFunc("GET /api/config", s.api(s.getConfig, false))
	mux.HandleFunc("POST /api/auth/register", s.api(s.register, false))
	mux.HandleFunc("POST /api/auth/login", s.api(s.login, false))
	mux.HandleFunc("POST /api/auth/logout", s.api(s.logout, false))
	mux.HandleFunc("GET /api/auth/oauth/{provider}/start", s.oauthStart)
	mux.HandleFunc("GET /api/auth/oauth/{provider}/callback", s.oauthCallback)
	mux.HandleFunc("GET /api/auth/oauth/pending", s.api(s.pendingSignup, false))
	mux.HandleFunc("DELETE /api/auth/oauth/pending", s.api(s.cancelPending, false))
	mux.HandleFunc("POST /api/auth/oauth/complete", s.api(s.completeSignup, false))

	// Account
	mux.HandleFunc("GET /api/me", s.api(s.me, true))
	mux.HandleFunc("PATCH /api/me", s.api(s.updateMe, true))
	mux.HandleFunc("POST /api/me/password", s.api(s.changePassword, true))
	mux.HandleFunc("GET /api/me/logins", s.api(s.myLogins, true))
	mux.HandleFunc("DELETE /api/me/logins/{id}", s.api(s.unlinkMine, true))
	mux.HandleFunc("GET /api/users", s.api(s.searchUsers, true))
	mux.HandleFunc("GET /api/users/{username}", s.api(s.userStats, true))

	// Notifications
	mux.HandleFunc("GET /api/notifications", s.api(s.listNotifications, true))
	mux.HandleFunc("POST /api/notifications/read", s.api(s.markRead, true))
	mux.HandleFunc("POST /api/push/subscribe", s.api(s.pushSubscribe, true))
	mux.HandleFunc("POST /api/push/unsubscribe", s.api(s.pushUnsubscribe, true))
	mux.HandleFunc("POST /api/push/test", s.api(s.pushTest, true))

	// Leagues
	mux.HandleFunc("GET /api/leagues", s.api(s.myLeagues, true))
	mux.HandleFunc("POST /api/leagues", s.api(s.createLeague, true))
	mux.HandleFunc("GET /api/leagues/discover", s.api(s.discoverLeagues, true))
	mux.HandleFunc("GET /api/leagues/{id}", s.api(s.getLeague, true))
	mux.HandleFunc("PATCH /api/leagues/{id}", s.api(s.updateLeague, true))
	mux.HandleFunc("DELETE /api/leagues/{id}", s.api(s.deleteLeague, true))
	mux.HandleFunc("POST /api/leagues/{id}/start", s.api(s.startLeague, true))
	mux.HandleFunc("POST /api/leagues/{id}/end", s.api(s.endLeague, true))
	mux.HandleFunc("POST /api/leagues/{id}/rounds", s.api(s.addRound, true))
	mux.HandleFunc("PUT /api/leagues/{id}/rounds/order", s.api(s.reorderRounds, true))
	mux.HandleFunc("POST /api/leagues/{id}/rounds/bulk", s.api(s.addRounds, true))
	mux.HandleFunc("POST /api/leagues/{id}/rounds/copy", s.api(s.copyRounds, true))
	mux.HandleFunc("GET /api/round-ideas", s.api(s.roundIdeas, true))
	mux.HandleFunc("POST /api/leagues/{id}/join", s.api(s.requestJoin, true))
	mux.HandleFunc("DELETE /api/leagues/{id}/join", s.api(s.cancelJoin, true))
	mux.HandleFunc("POST /api/leagues/{id}/invites", s.api(s.invite, true))
	mux.HandleFunc("PATCH /api/leagues/{id}/members/{userId}", s.api(s.setRole, true))
	mux.HandleFunc("DELETE /api/leagues/{id}/members/{userId}", s.api(s.removeMember, true))
	mux.HandleFunc("POST /api/leagues/{id}/broadcast", s.api(s.broadcast, true))
	mux.HandleFunc("GET /api/invites", s.api(s.myInvites, true))
	mux.HandleFunc("POST /api/invites/{id}/accept", s.api(s.acceptInvite, true))
	mux.HandleFunc("DELETE /api/invites/{id}", s.api(s.cancelInvite, true))
	mux.HandleFunc("POST /api/join-requests/{id}", s.api(s.resolveJoin, true))

	// Rounds and play
	mux.HandleFunc("GET /api/rounds/{id}", s.api(s.getRound, true))
	mux.HandleFunc("PATCH /api/rounds/{id}", s.api(s.updateRound, true))
	mux.HandleFunc("DELETE /api/rounds/{id}", s.api(s.deleteRound, true))
	mux.HandleFunc("POST /api/rounds/{id}/push", s.api(s.pushRound, true))
	mux.HandleFunc("POST /api/rounds/{id}/advance", s.api(s.advanceRound, true))
	mux.HandleFunc("POST /api/rounds/{id}/skip", s.api(s.skipRound(true), true))
	mux.HandleFunc("DELETE /api/rounds/{id}/skip", s.api(s.skipRound(false), true))
	mux.HandleFunc("POST /api/rounds/{id}/submissions", s.api(s.submit, true))
	mux.HandleFunc("POST /api/rounds/{id}/ballot", s.api(s.vote, true))
	mux.HandleFunc("PUT /api/rounds/{id}/ballot/draft", s.api(s.saveBallotDraft, true))
	mux.HandleFunc("POST /api/rounds/{id}/drafts", s.api(s.createDraft, true))
	mux.HandleFunc("PUT /api/rounds/{id}/drafts/order", s.api(s.reorderDrafts, true))
	mux.HandleFunc("PATCH /api/drafts/{ref}", s.api(s.updateDraft, true))
	mux.HandleFunc("DELETE /api/drafts/{ref}", s.api(s.deleteDraft, true))
	mux.HandleFunc("POST /api/drafts/{ref}/submit", s.api(s.submitDraft, true))
	mux.HandleFunc("DELETE /api/submissions/{id}", s.api(s.deleteSubmission, true))
	mux.HandleFunc("POST /api/submissions/{id}/comments", s.api(s.addComment, true))
	mux.HandleFunc("DELETE /api/comments/{id}", s.api(s.deleteComment, true))
	mux.HandleFunc("POST /api/preview", s.api(s.preview, true))

	// Superuser
	mux.HandleFunc("GET /api/admin/users", s.admin(s.adminUsers))
	mux.HandleFunc("POST /api/admin/users", s.admin(s.adminCreateUser))
	mux.HandleFunc("PATCH /api/admin/users/{id}", s.admin(s.adminEditUser))
	mux.HandleFunc("DELETE /api/admin/users/{id}", s.admin(s.adminDeleteUser))
	mux.HandleFunc("GET /api/admin/users/{id}/logins", s.admin(s.adminUserLogins))
	mux.HandleFunc("DELETE /api/admin/users/{id}/logins/{loginId}", s.admin(s.adminUnlink))
	mux.HandleFunc("GET /api/admin/leagues", s.admin(s.adminLeagues))
	mux.HandleFunc("GET /api/admin/settings", s.admin(s.adminSettings))
	mux.HandleFunc("PUT /api/admin/settings", s.admin(s.adminSaveSettings))
	mux.HandleFunc("POST /api/admin/broadcast", s.admin(s.adminBroadcast))

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, apperr.NotFound("no such endpoint"))
	})
	mux.Handle("/", s.static)
	return s.recoverer(s.securityHeaders(s.logRequests(mux)))
}

// handlerFunc is an API handler that returns a value to encode as JSON.
type handlerFunc func(r *http.Request, u *accounts.User) (any, error)

func (s *Server) api(h handlerFunc, requireAuth bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Header.Get(csrfHeader) == "" {
			writeError(w, apperr.Forbidden("missing %s header", csrfHeader))
			return
		}
		u := s.currentUser(r)
		if requireAuth && u == nil {
			writeError(w, apperr.Unauthorized("please log in"))
			return
		}
		ctx := context.WithValue(r.Context(), responseWriterKey{}, w)
		out, err := h(r.WithContext(ctx), u)
		if err != nil {
			s.handleError(w, r, err)
			return
		}
		if out == nil {
			out = map[string]bool{"ok": true}
		}
		writeJSON(w, http.StatusOK, out)
	}
}

func (s *Server) admin(h handlerFunc) http.HandlerFunc {
	return s.api(func(r *http.Request, u *accounts.User) (any, error) {
		if !u.IsAdmin {
			return nil, apperr.Forbidden("superuser only")
		}
		return h(r, u)
	}, true)
}

type responseWriterKey struct{}

// writerFrom gives handlers access to the ResponseWriter (for cookies).
func writerFrom(r *http.Request) http.ResponseWriter {
	return r.Context().Value(responseWriterKey{}).(http.ResponseWriter)
}

func (s *Server) currentUser(r *http.Request) *accounts.User {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	u, err := s.accounts.SessionUser(r.Context(), c.Value)
	if err != nil {
		return nil
	}
	return u
}

func actor(u *accounts.User) leagues.Actor {
	if u == nil {
		return leagues.Actor{}
	}
	return leagues.Actor{ID: u.ID, Admin: u.IsAdmin}
}

func (s *Server) handleError(w http.ResponseWriter, r *http.Request, err error) {
	if _, ok := apperr.As(err); ok {
		writeError(w, err)
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, apperr.NotFound("not found"))
		return
	}
	if errors.Is(err, context.Canceled) {
		return
	}
	s.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	writeError(w, &apperr.Error{Status: http.StatusInternalServerError, Message: "something went wrong"})
}

func writeError(w http.ResponseWriter, err error) {
	e, _ := apperr.As(err)
	writeJSON(w, e.Status, map[string]string{"error": e.Message})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decode(r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil {
		return apperr.BadRequest("invalid request body")
	}
	return nil
}

func pathID(r *http.Request, name string) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		return 0, apperr.NotFound("not found")
	}
	return id, nil
}

func queryInt(r *http.Request, name string, def, maxVal int) int {
	n, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil || n < 0 {
		return def
	}
	return min(n, maxVal)
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.db.Ping(ctx); err != nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok"))
}

// --- middleware ---

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sr := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sr, r)
		if strings.HasPrefix(r.URL.Path, "/api/") || sr.status >= 500 {
			s.log.Debug("http", "method", r.Method, "path", r.URL.Path, "status", sr.status, "dur", time.Since(start))
		}
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p)
				}
				s.log.Error("panic", "path", r.URL.Path, "panic", p)
				writeError(w, &apperr.Error{Status: http.StatusInternalServerError, Message: "something went wrong"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		// YouTube embeds refuse to play without a referrer, so keep the origin.
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Content-Security-Policy", "frame-ancestors 'self'; object-src 'none'; base-uri 'self'")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first, _, _ := strings.Cut(xff, ",")
		return strings.TrimSpace(first)
	}
	if xr := r.Header.Get("X-Real-IP"); xr != "" {
		return xr
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) secureCookies(r *http.Request) bool {
	return strings.HasPrefix(s.cfg.BaseURL, "https://") || r.TLS != nil ||
		strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}
