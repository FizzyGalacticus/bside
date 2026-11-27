package httpapi

import (
	"net/http"
	"strings"

	"github.com/FizzyGalacticus/bside/internal/accounts"
	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/ideas"
	"github.com/FizzyGalacticus/bside/internal/leagues"
	"github.com/FizzyGalacticus/bside/internal/notify"
	"github.com/FizzyGalacticus/bside/internal/sso"
	"github.com/FizzyGalacticus/bside/internal/webpush"
)

// --- auth & account ---

func (s *Server) getConfig(r *http.Request, u *accounts.User) (any, error) {
	return map[string]any{
		"signupsOpen":    s.accounts.SignupsOpen(r.Context()),
		"firstRun":       s.accounts.FirstRun(r.Context()),
		"passwordLogin":  s.accounts.PasswordLoginAllowed(r.Context()),
		"loginProviders": providerInfos(s.enabledProviders(r.Context())),
		"vapidPublicKey": s.notify.PublicKey(),
		"providers":      s.music.Names(),
		"version":        s.cfg.Version,
		"me":             u,
	}, nil
}

type credentials struct {
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
	Password    string `json:"password"`
}

func (s *Server) startSession(r *http.Request, u *accounts.User) (any, error) {
	if err := s.issueSession(writerFrom(r), r, u); err != nil {
		return nil, err
	}
	return u, nil
}

func (s *Server) register(r *http.Request, _ *accounts.User) (any, error) {
	if !s.limiter.allow("register:" + clientIP(r)) {
		return nil, &apperr.Error{Status: http.StatusTooManyRequests, Message: "too many attempts; try again in a minute"}
	}
	var c credentials
	if err := decode(r, &c); err != nil {
		return nil, err
	}
	u, err := s.accounts.Register(r.Context(), c.Username, c.DisplayName, c.Password)
	if err != nil {
		return nil, err
	}
	return s.startSession(r, u)
}

func (s *Server) login(r *http.Request, _ *accounts.User) (any, error) {
	if !s.limiter.allow("login:" + clientIP(r)) {
		return nil, &apperr.Error{Status: http.StatusTooManyRequests, Message: "too many attempts; try again in a minute"}
	}
	var c credentials
	if err := decode(r, &c); err != nil {
		return nil, err
	}
	u, err := s.accounts.Authenticate(r.Context(), c.Username, c.Password)
	if err != nil {
		return nil, err
	}
	return s.startSession(r, u)
}

func (s *Server) logout(r *http.Request, _ *accounts.User) (any, error) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		_ = s.accounts.DeleteSession(r.Context(), c.Value)
	}
	http.SetCookie(writerFrom(r), &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	return nil, nil
}

func (s *Server) me(_ *http.Request, u *accounts.User) (any, error) { return u, nil }

func (s *Server) updateMe(r *http.Request, u *accounts.User) (any, error) {
	var body struct {
		DisplayName *string `json:"displayName"`
		AutoSubmit  *bool   `json:"autoSubmit"`
		Private     *bool   `json:"private"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	if body.DisplayName != nil {
		if _, err := s.accounts.UpdateProfile(r.Context(), u.ID, *body.DisplayName); err != nil {
			return nil, err
		}
	}
	if body.Private != nil {
		if err := s.accounts.SetPrivate(r.Context(), u.ID, *body.Private); err != nil {
			return nil, err
		}
	}
	if body.AutoSubmit != nil {
		if err := s.accounts.SetAutoSubmit(r.Context(), u.ID, *body.AutoSubmit); err != nil {
			return nil, err
		}
	}
	return s.accounts.Get(r.Context(), u.ID)
}

func (s *Server) changePassword(r *http.Request, u *accounts.User) (any, error) {
	var body struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return nil, s.accounts.ChangePassword(r.Context(), u.ID, body.Current, body.New)
}

func (s *Server) searchUsers(r *http.Request, _ *accounts.User) (any, error) {
	q := trimmed(r.URL.Query().Get("q"))
	if len(q) < 1 {
		return []accounts.User{}, nil
	}
	// Invite search: private and disabled accounts stay hidden.
	return s.accounts.Search(r.Context(), q, queryInt(r, "limit", 10, 50), 0, accounts.SearchOptions{})
}

func (s *Server) userStats(r *http.Request, u *accounts.User) (any, error) {
	id, err := s.leagues.UserIDByUsername(r.Context(), accounts.NormalizeUsername(r.PathValue("username")))
	if err != nil {
		return nil, err
	}
	return s.leagues.UserStats(r.Context(), actor(u), id)
}

// --- notifications ---

func (s *Server) listNotifications(r *http.Request, u *accounts.User) (any, error) {
	items, unread, err := s.notify.List(r.Context(), u.ID, queryInt(r, "limit", 30, 100))
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": items, "unread": unread}, nil
}

func (s *Server) markRead(r *http.Request, u *accounts.User) (any, error) {
	var body struct {
		IDs []int64 `json:"ids"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return nil, s.notify.MarkRead(r.Context(), u.ID, body.IDs)
}

func (s *Server) pushSubscribe(r *http.Request, u *accounts.User) (any, error) {
	var sub webpush.Subscription
	if err := decode(r, &sub); err != nil {
		return nil, err
	}
	return nil, s.notify.Subscribe(r.Context(), u.ID, sub)
}

func (s *Server) pushUnsubscribe(r *http.Request, u *accounts.User) (any, error) {
	var body struct {
		Endpoint string `json:"endpoint"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return nil, s.notify.Unsubscribe(r.Context(), u.ID, body.Endpoint)
}

func (s *Server) pushTest(r *http.Request, u *accounts.User) (any, error) {
	return nil, s.notify.Notify(r.Context(), []int64{u.ID}, notify.Message{
		Title: "Notifications are working 🎧",
		Body:  "You'll hear from B-Side when rounds open, close and finish.",
		Link:  "#/",
	})
}

// --- leagues ---

func (s *Server) myLeagues(r *http.Request, u *accounts.User) (any, error) {
	return s.leagues.MyLeagues(r.Context(), actor(u))
}

func (s *Server) discoverLeagues(r *http.Request, u *accounts.User) (any, error) {
	return s.leagues.SearchPublic(r.Context(), actor(u), r.URL.Query().Get("q"), queryInt(r, "limit", 30, 100), queryInt(r, "offset", 0, 1<<30))
}

func (s *Server) createLeague(r *http.Request, u *accounts.User) (any, error) {
	var in leagues.LeagueInput
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	return s.leagues.Create(r.Context(), actor(u), in)
}

func (s *Server) getLeague(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return s.leagues.Get(r.Context(), actor(u), id)
}

func (s *Server) updateLeague(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in leagues.LeagueInput
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	return s.leagues.Update(r.Context(), actor(u), id, in)
}

func (s *Server) deleteLeague(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.leagues.Delete(r.Context(), actor(u), id)
}

func (s *Server) startLeague(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var body struct {
		StartAt *int64 `json:"startAt"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return s.leagues.Start(r.Context(), actor(u), id, body.StartAt)
}

func (s *Server) endLeague(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.leagues.End(r.Context(), actor(u), id)
}

func (s *Server) addRound(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in leagues.RoundInput
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	return s.leagues.AddRound(r.Context(), actor(u), id, in)
}

func (s *Server) addRounds(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var body struct {
		Rounds []leagues.RoundInput `json:"rounds"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return s.leagues.AddRounds(r.Context(), actor(u), id, body.Rounds)
}

func (s *Server) copyRounds(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var body struct {
		RoundIDs []int64 `json:"roundIds"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return s.leagues.CopyRounds(r.Context(), actor(u), id, body.RoundIDs)
}

func (s *Server) roundIdeas(_ *http.Request, _ *accounts.User) (any, error) {
	return ideas.All(), nil
}

func (s *Server) reorderRounds(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var body struct {
		IDs []int64 `json:"ids"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return s.leagues.Reorder(r.Context(), actor(u), id, body.IDs)
}

func (s *Server) requestJoin(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var body struct {
		Message string `json:"message"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	joined, err := s.leagues.RequestJoin(r.Context(), actor(u), id, body.Message)
	return map[string]bool{"joined": joined}, err
}

func (s *Server) cancelJoin(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.leagues.CancelJoinRequest(r.Context(), actor(u), id)
}

func (s *Server) invite(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var body struct {
		UserID   int64  `json:"userId"`
		Username string `json:"username"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	if body.UserID == 0 {
		target, err := s.accounts.GetByUsername(r.Context(), body.Username)
		if err != nil {
			return nil, apperr.NotFound("no user named %q", body.Username)
		}
		body.UserID = target.ID
	}
	joined, err := s.leagues.Invite(r.Context(), actor(u), id, body.UserID)
	return map[string]bool{"joined": joined}, err
}

func (s *Server) setRole(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	uid, err := pathID(r, "userId")
	if err != nil {
		return nil, err
	}
	var body struct {
		Role string `json:"role"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return nil, s.leagues.SetRole(r.Context(), actor(u), id, uid, body.Role)
}

func (s *Server) removeMember(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	uid, err := pathID(r, "userId")
	if err != nil {
		return nil, err
	}
	return nil, s.leagues.RemoveMember(r.Context(), actor(u), id, uid)
}

type message struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

func (s *Server) broadcast(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var m message
	if err := decode(r, &m); err != nil {
		return nil, err
	}
	return nil, s.leagues.Broadcast(r.Context(), actor(u), id, m.Title, m.Body)
}

func (s *Server) myInvites(r *http.Request, u *accounts.User) (any, error) {
	return s.leagues.MyInvites(r.Context(), actor(u))
}

func (s *Server) acceptInvite(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	leagueID, err := s.leagues.AcceptInvite(r.Context(), actor(u), id)
	return map[string]int64{"leagueId": leagueID}, err
}

func (s *Server) cancelInvite(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.leagues.CancelInvite(r.Context(), actor(u), id)
}

func (s *Server) resolveJoin(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var body struct {
		Approve bool `json:"approve"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return nil, s.leagues.ResolveJoinRequest(r.Context(), actor(u), id, body.Approve)
}

// --- rounds & play ---

func (s *Server) getRound(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return s.leagues.GetRound(r.Context(), actor(u), id)
}

func (s *Server) updateRound(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in leagues.RoundInput
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	return s.leagues.UpdateRound(r.Context(), actor(u), id, in)
}

func (s *Server) deleteRound(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.leagues.DeleteRound(r.Context(), actor(u), id)
}

func (s *Server) pushRound(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var body struct {
		Phase   string `json:"phase"`
		Seconds int64  `json:"seconds"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return s.leagues.Push(r.Context(), actor(u), id, body.Phase, body.Seconds)
}

func (s *Server) advanceRound(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return s.leagues.Advance(r.Context(), actor(u), id)
}

func (s *Server) skipRound(skip bool) handlerFunc {
	return func(r *http.Request, u *accounts.User) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		return nil, s.leagues.SetSkip(r.Context(), actor(u), id, skip)
	}
}

func (s *Server) submit(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in leagues.SubmitInput
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	return s.leagues.Submit(r.Context(), actor(u), id, in)
}

func (s *Server) vote(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var body struct {
		Votes []leagues.BallotEntry `json:"votes"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return nil, s.leagues.Vote(r.Context(), actor(u), id, body.Votes)
}

func (s *Server) saveBallotDraft(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var body struct {
		Votes []leagues.BallotEntry `json:"votes"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return nil, s.leagues.SaveBallotDraft(r.Context(), actor(u), id, body.Votes)
}

func (s *Server) createDraft(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in leagues.DraftInput
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	return s.leagues.CreateDraft(r.Context(), actor(u), id, in)
}

func (s *Server) updateDraft(r *http.Request, u *accounts.User) (any, error) {
	var in leagues.DraftInput
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	return s.leagues.UpdateDraft(r.Context(), actor(u), r.PathValue("ref"), in)
}

func (s *Server) deleteDraft(r *http.Request, u *accounts.User) (any, error) {
	return nil, s.leagues.DeleteDraft(r.Context(), actor(u), r.PathValue("ref"))
}

func (s *Server) submitDraft(r *http.Request, u *accounts.User) (any, error) {
	return s.leagues.SubmitDraft(r.Context(), actor(u), r.PathValue("ref"))
}

func (s *Server) reorderDrafts(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return s.leagues.ReorderDrafts(r.Context(), actor(u), id, body.IDs)
}

func (s *Server) deleteSubmission(r *http.Request, u *accounts.User) (any, error) {
	return nil, s.leagues.DeleteSubmission(r.Context(), actor(u), r.PathValue("id"))
}

func (s *Server) addComment(r *http.Request, u *accounts.User) (any, error) {
	ref := r.PathValue("id")
	var body struct {
		Body       string `json:"body"`
		Visibility string `json:"visibility"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return s.leagues.AddComment(r.Context(), actor(u), ref, body.Body, body.Visibility)
}

func (s *Server) deleteComment(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.leagues.DeleteComment(r.Context(), actor(u), id)
}

func (s *Server) preview(r *http.Request, _ *accounts.User) (any, error) {
	if !s.limiter.allow("preview:" + clientIP(r)) {
		return nil, &apperr.Error{Status: http.StatusTooManyRequests, Message: "slow down a little"}
	}
	var body struct {
		URL string `json:"url"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return s.leagues.PreviewLink(r.Context(), body.URL)
}

// --- superuser ---

func (s *Server) adminUsers(r *http.Request, _ *accounts.User) (any, error) {
	return s.accounts.Search(r.Context(), r.URL.Query().Get("q"), queryInt(r, "limit", 50, 200), queryInt(r, "offset", 0, 1<<30),
		accounts.SearchOptions{IncludeDisabled: true, IncludePrivate: true})
}

func (s *Server) adminCreateUser(r *http.Request, _ *accounts.User) (any, error) {
	var body struct {
		credentials
		IsAdmin bool `json:"isAdmin"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return s.accounts.Create(r.Context(), body.Username, body.DisplayName, body.Password, body.IsAdmin)
}

func (s *Server) adminEditUser(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var upd accounts.AdminUpdate
	if err := decode(r, &upd); err != nil {
		return nil, err
	}
	return s.accounts.AdminEdit(r.Context(), u.ID, id, upd)
}

func (s *Server) adminDeleteUser(r *http.Request, u *accounts.User) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	if id == u.ID {
		return nil, apperr.BadRequest("you can't delete your own account")
	}
	return nil, s.accounts.Delete(r.Context(), id)
}

func (s *Server) adminLeagues(r *http.Request, u *accounts.User) (any, error) {
	return s.leagues.AdminList(r.Context(), actor(u), r.URL.Query().Get("q"), queryInt(r, "limit", 50, 200), queryInt(r, "offset", 0, 1<<30))
}

type siteSettings struct {
	SignupsOpen       bool               `json:"signupsOpen"`
	PasswordLogin     bool               `json:"passwordLogin"`
	DisabledProviders []string           `json:"disabledProviders"`
	Providers         []sso.ProviderInfo `json:"providers,omitempty"`
	BaseURL           string             `json:"baseUrl,omitempty"`
	// PrivacyPolicy is nil on saves that leave the policy unchanged.
	PrivacyPolicy        *string `json:"privacyPolicy,omitempty"`
	DefaultPrivacyPolicy string  `json:"defaultPrivacyPolicy,omitempty"`
}

func (s *Server) adminSettings(r *http.Request, _ *accounts.User) (any, error) {
	ctx := r.Context()
	return siteSettings{
		SignupsOpen:          s.accounts.SignupsOpen(ctx),
		PasswordLogin:        s.accounts.PasswordLoginAllowed(ctx),
		DisabledProviders:    append([]string{}, s.disabledProviders(ctx)...),
		Providers:            providerInfos(s.providers),
		BaseURL:              s.cfg.BaseURL,
		PrivacyPolicy:        new(s.privacyPolicy(ctx)),
		DefaultPrivacyPolicy: defaultPrivacyPolicy,
	}, nil
}

func (s *Server) adminSaveSettings(r *http.Request, _ *accounts.User) (any, error) {
	var body siteSettings
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	ctx := r.Context()
	if !body.PasswordLogin && len(s.providers) == len(body.DisabledProviders) {
		return nil, apperr.BadRequest("turn on at least one sign-in provider before turning off passwords")
	}
	if err := s.accounts.SetSignupsOpen(ctx, body.SignupsOpen); err != nil {
		return nil, err
	}
	if err := s.accounts.SetPasswordLoginAllowed(ctx, body.PasswordLogin); err != nil {
		return nil, err
	}
	if err := s.db.SetSetting(ctx, settingDisabledProvider, strings.Join(body.DisabledProviders, ",")); err != nil {
		return nil, err
	}
	if body.PrivacyPolicy != nil {
		if err := s.setPrivacyPolicy(ctx, *body.PrivacyPolicy); err != nil {
			return nil, err
		}
	}
	return s.adminSettings(r, nil)
}

func (s *Server) adminBroadcast(r *http.Request, _ *accounts.User) (any, error) {
	var m message
	if err := decode(r, &m); err != nil {
		return nil, err
	}
	if trimmed(m.Title) == "" {
		return nil, apperr.BadRequest("a title is required")
	}
	ctx := r.Context()
	var ids []int64
	for offset := 0; ; offset += 500 {
		users, err := s.accounts.Search(ctx, "", 500, offset, accounts.SearchOptions{IncludePrivate: true})
		if err != nil {
			return nil, err
		}
		for _, u := range users {
			ids = append(ids, u.ID)
		}
		if len(users) < 500 {
			break
		}
	}
	return map[string]int{"sent": len(ids)}, s.notify.Notify(ctx, ids, notify.Message{Title: m.Title, Body: m.Body, Link: "#/"})
}
