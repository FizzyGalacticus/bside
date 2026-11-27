package leagues

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/notify"
	"github.com/FizzyGalacticus/bside/internal/store"
)

// JoinReq is a pending request to join a public league.
type JoinReq struct {
	ID        int64   `json:"id"`
	User      UserRef `json:"user"`
	Message   string  `json:"message"`
	CreatedAt int64   `json:"createdAt"`
}

// InviteRef is a pending invitation.
type InviteRef struct {
	ID        int64    `json:"id"`
	League    *IDName  `json:"league,omitempty"`
	User      UserRef  `json:"user"`
	InvitedBy *UserRef `json:"invitedBy"`
	CreatedAt int64    `json:"createdAt"`
}

// IDName is a tiny reference to a league.
type IDName struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func (s *Service) members(ctx context.Context, leagueID int64) ([]Member, error) {
	rows, err := s.db.Query(ctx, `SELECT u.id, u.username, u.display_name, m.role, m.joined_at
		FROM league_members m JOIN users u ON u.id = m.user_id WHERE m.league_id = ?
		ORDER BY CASE m.role WHEN 'owner' THEN 0 WHEN 'cohost' THEN 1 ELSE 2 END, u.display_name`, leagueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.ID, &m.Username, &m.DisplayName, &m.Role, &m.JoinedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Service) joinRequests(ctx context.Context, leagueID int64) ([]JoinReq, error) {
	rows, err := s.db.Query(ctx, `SELECT j.id, u.id, u.username, u.display_name, j.message, j.created_at
		FROM join_requests j JOIN users u ON u.id = j.user_id WHERE j.league_id = ? ORDER BY j.created_at`, leagueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []JoinReq{}
	for rows.Next() {
		var j JoinReq
		if err := rows.Scan(&j.ID, &j.User.ID, &j.User.Username, &j.User.DisplayName, &j.Message, &j.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Service) queryInvites(ctx context.Context, where string, arg int64) ([]InviteRef, error) {
	rows, err := s.db.Query(ctx, `SELECT i.id, l.id, l.name, u.id, u.username, u.display_name,
		b.id, b.username, b.display_name, i.created_at
		FROM invites i
		JOIN leagues l ON l.id = i.league_id
		JOIN users u ON u.id = i.user_id
		LEFT JOIN users b ON b.id = i.invited_by
		WHERE `+where+` ORDER BY i.created_at DESC`, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InviteRef{}
	for rows.Next() {
		var inv InviteRef
		var lg IDName
		var bID sql.NullInt64
		var bUser, bName sql.NullString
		if err := rows.Scan(&inv.ID, &lg.ID, &lg.Name, &inv.User.ID, &inv.User.Username, &inv.User.DisplayName,
			&bID, &bUser, &bName, &inv.CreatedAt); err != nil {
			return nil, err
		}
		inv.League = &lg
		if bID.Valid {
			inv.InvitedBy = &UserRef{ID: bID.Int64, Username: bUser.String, DisplayName: bName.String}
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

func (s *Service) pendingInvites(ctx context.Context, leagueID int64) ([]InviteRef, error) {
	return s.queryInvites(ctx, `i.league_id = ?`, leagueID)
}

// MyInvites lists invitations addressed to the actor.
func (s *Service) MyInvites(ctx context.Context, actor Actor) ([]InviteRef, error) {
	return s.queryInvites(ctx, `i.user_id = ?`, actor.ID)
}

func addMember(ctx context.Context, tx store.Querier, leagueID, userID int64, role string, now int64) error {
	if _, err := tx.Exec(ctx, `DELETE FROM join_requests WHERE league_id = ? AND user_id = ?`, leagueID, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM invites WHERE league_id = ? AND user_id = ?`, leagueID, userID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO league_members (league_id, user_id, role, joined_at) VALUES (?, ?, ?, ?)`,
		leagueID, userID, role, now)
	if store.IsUniqueViolation(err) {
		return nil
	}
	return err
}

func (s *Service) userRef(ctx context.Context, userID int64) (UserRef, error) {
	var u UserRef
	err := s.db.QueryRow(ctx, `SELECT id, username, display_name FROM users WHERE id = ?`, userID).
		Scan(&u.ID, &u.Username, &u.DisplayName)
	if errors.Is(err, sql.ErrNoRows) {
		return u, apperr.NotFound("user not found")
	}
	return u, err
}

// RequestJoin asks to join a public league. If the actor already has an
// invite, they join immediately.
func (s *Service) RequestJoin(ctx context.Context, actor Actor, leagueID int64, message string) (joined bool, err error) {
	a, err := s.viewable(ctx, actor, leagueID)
	if err != nil {
		return false, err
	}
	switch {
	case a.member():
		return false, apperr.Conflict("you're already in this league")
	case a.league.Status == LeagueFinished:
		return false, apperr.Conflict("this league has finished")
	case a.invited:
		return true, s.db.InTx(ctx, func(tx store.Querier) error {
			return addMember(ctx, tx, leagueID, actor.ID, RoleMember, s.unix())
		})
	case !a.league.IsPublic:
		return false, apperr.Forbidden("this league is invite-only")
	case !a.league.AcceptingRequests:
		return false, apperr.Forbidden("this league isn't taking join requests right now")
	}
	message = strings.TrimSpace(message)
	if utf8.RuneCountInString(message) > 500 {
		return false, apperr.BadRequest("message is too long")
	}
	_, err = s.db.Exec(ctx, `INSERT INTO join_requests (league_id, user_id, message, created_at) VALUES (?, ?, ?, ?)`,
		leagueID, actor.ID, message, s.unix())
	if store.IsUniqueViolation(err) {
		return false, apperr.Conflict("you've already asked to join")
	}
	if err != nil {
		return false, err
	}
	u, _ := s.userRef(ctx, actor.ID)
	hosts, err := hostIDs(ctx, s.db, leagueID)
	if err != nil {
		return false, err
	}
	s.notify(ctx, hosts, notify.Message{
		Title: "Join request for " + a.league.Name,
		Body:  u.DisplayName + " (@" + u.Username + ") wants to join.",
		Link:  leagueLink(leagueID) + "/members",
	})
	return false, nil
}

// CancelJoinRequest withdraws the actor's own request.
func (s *Service) CancelJoinRequest(ctx context.Context, actor Actor, leagueID int64) error {
	_, err := s.db.Exec(ctx, `DELETE FROM join_requests WHERE league_id = ? AND user_id = ?`, leagueID, actor.ID)
	return err
}

// ResolveJoinRequest approves or denies a join request.
func (s *Service) ResolveJoinRequest(ctx context.Context, actor Actor, requestID int64, approve bool) error {
	var leagueID, userID int64
	err := s.db.QueryRow(ctx, `SELECT league_id, user_id FROM join_requests WHERE id = ?`, requestID).Scan(&leagueID, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		return apperr.NotFound("that request no longer exists")
	}
	if err != nil {
		return err
	}
	a, err := s.hostAccess(ctx, actor, leagueID)
	if err != nil {
		return err
	}
	if !approve {
		_, err := s.db.Exec(ctx, `DELETE FROM join_requests WHERE id = ?`, requestID)
		return err
	}
	if err := s.db.InTx(ctx, func(tx store.Querier) error {
		return addMember(ctx, tx, leagueID, userID, RoleMember, s.unix())
	}); err != nil {
		return err
	}
	s.notify(ctx, []int64{userID}, notify.Message{
		Title: "You're in!",
		Body:  "Your request to join " + a.league.Name + " was approved.",
		Link:  leagueLink(leagueID),
	})
	return nil
}

// Invite invites a user by username. If they had asked to join, they are
// added immediately.
func (s *Service) Invite(ctx context.Context, actor Actor, leagueID, userID int64) (joined bool, err error) {
	a, err := s.hostAccess(ctx, actor, leagueID)
	if err != nil {
		return false, err
	}
	if a.league.Status == LeagueFinished {
		return false, apperr.Conflict("this league has finished")
	}
	target, err := s.userRef(ctx, userID)
	if err != nil {
		return false, err
	}
	role, err := memberRole(ctx, s.db, leagueID, userID)
	if err != nil {
		return false, err
	}
	if role != "" {
		return false, apperr.Conflict("%s is already in this league", target.DisplayName)
	}
	var requested int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM join_requests WHERE league_id = ? AND user_id = ?`,
		leagueID, userID).Scan(&requested); err != nil {
		return false, err
	}
	if requested > 0 {
		return true, s.ResolveJoinRequestByUser(ctx, actor, leagueID, userID)
	}
	_, err = s.db.Exec(ctx, `INSERT INTO invites (league_id, user_id, invited_by, created_at) VALUES (?, ?, ?, ?)`,
		leagueID, userID, actor.ID, s.unix())
	if store.IsUniqueViolation(err) {
		return false, apperr.Conflict("%s has already been invited", target.DisplayName)
	}
	if err != nil {
		return false, err
	}
	inviter, _ := s.userRef(ctx, actor.ID)
	s.notify(ctx, []int64{userID}, notify.Message{
		Title: "You're invited to " + a.league.Name,
		Body:  inviter.DisplayName + " invited you to join their music league.",
		Link:  "#/",
	})
	return false, nil
}

// ResolveJoinRequestByUser approves a pending request identified by user.
func (s *Service) ResolveJoinRequestByUser(ctx context.Context, actor Actor, leagueID, userID int64) error {
	var id int64
	err := s.db.QueryRow(ctx, `SELECT id FROM join_requests WHERE league_id = ? AND user_id = ?`, leagueID, userID).Scan(&id)
	if err != nil {
		return store.NotFound(err)
	}
	return s.ResolveJoinRequest(ctx, actor, id, true)
}

// CancelInvite revokes an invitation (host) or declines it (invitee).
func (s *Service) CancelInvite(ctx context.Context, actor Actor, inviteID int64) error {
	var leagueID, userID int64
	err := s.db.QueryRow(ctx, `SELECT league_id, user_id FROM invites WHERE id = ?`, inviteID).Scan(&leagueID, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		return apperr.NotFound("that invite no longer exists")
	}
	if err != nil {
		return err
	}
	if userID != actor.ID {
		if _, err := s.hostAccess(ctx, actor, leagueID); err != nil {
			return err
		}
	}
	_, err = s.db.Exec(ctx, `DELETE FROM invites WHERE id = ?`, inviteID)
	return err
}

// AcceptInvite joins the league an invite is for.
func (s *Service) AcceptInvite(ctx context.Context, actor Actor, inviteID int64) (int64, error) {
	var leagueID int64
	err := s.db.QueryRow(ctx, `SELECT league_id FROM invites WHERE id = ? AND user_id = ?`, inviteID, actor.ID).Scan(&leagueID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, apperr.NotFound("that invite no longer exists")
	}
	if err != nil {
		return 0, err
	}
	err = s.db.InTx(ctx, func(tx store.Querier) error {
		return addMember(ctx, tx, leagueID, actor.ID, RoleMember, s.unix())
	})
	if err != nil {
		return 0, err
	}
	u, _ := s.userRef(ctx, actor.ID)
	hosts, err := hostIDs(ctx, s.db, leagueID)
	if err == nil {
		l, _ := getLeague(ctx, s.db, leagueID)
		name := ""
		if l != nil {
			name = l.Name
		}
		s.notify(ctx, hosts, notify.Message{
			Title: u.DisplayName + " joined " + name,
			Body:  "@" + u.Username + " accepted your invite.",
			Link:  leagueLink(leagueID) + "/members",
		})
	}
	return leagueID, nil
}

// RemoveMember removes someone from a league. Members may remove themselves
// (leave); hosts may remove members; only the owner or superuser can remove
// a co-host. The owner must transfer ownership before leaving.
func (s *Service) RemoveMember(ctx context.Context, actor Actor, leagueID, userID int64) error {
	a, err := s.viewable(ctx, actor, leagueID)
	if err != nil {
		return err
	}
	targetRole, err := memberRole(ctx, s.db, leagueID, userID)
	if err != nil {
		return err
	}
	switch {
	case targetRole == "":
		return apperr.NotFound("that user isn't in this league")
	case targetRole == RoleOwner && !actor.Admin:
		return apperr.Conflict("the owner must hand ownership to someone else before leaving")
	case userID == actor.ID:
	case actor.Admin || a.role == RoleOwner:
	case a.role == RoleCohost && targetRole == RoleMember:
	default:
		return apperr.Forbidden("you can't remove that member")
	}
	_, err = s.db.Exec(ctx, `DELETE FROM league_members WHERE league_id = ? AND user_id = ?`, leagueID, userID)
	return err
}

// SetRole changes a member's role. Setting "owner" transfers ownership and
// makes the previous owner a co-host.
func (s *Service) SetRole(ctx context.Context, actor Actor, leagueID, userID int64, role string) error {
	a, err := s.viewable(ctx, actor, leagueID)
	if err != nil {
		return err
	}
	if a.role != RoleOwner && !actor.Admin {
		return apperr.Forbidden("only the league owner can change roles")
	}
	if role != RoleOwner && role != RoleCohost && role != RoleMember {
		return apperr.BadRequest("unknown role %q", role)
	}
	current, err := memberRole(ctx, s.db, leagueID, userID)
	if err != nil {
		return err
	}
	if current == "" {
		return apperr.NotFound("that user isn't in this league")
	}
	if current == RoleOwner && role != RoleOwner {
		return apperr.Conflict("transfer ownership to someone else instead")
	}
	return s.db.InTx(ctx, func(tx store.Querier) error {
		if role == RoleOwner {
			if _, err := tx.Exec(ctx, `UPDATE league_members SET role = ? WHERE league_id = ? AND role = ?`,
				RoleCohost, leagueID, RoleOwner); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE league_members SET role = ? WHERE league_id = ? AND user_id = ?`, role, leagueID, userID)
		return err
	})
}

// Broadcast sends a custom notification to every member of a league.
func (s *Service) Broadcast(ctx context.Context, actor Actor, leagueID int64, title, body string) error {
	a, err := s.hostAccess(ctx, actor, leagueID)
	if err != nil {
		return err
	}
	title, body = strings.TrimSpace(title), strings.TrimSpace(body)
	if title == "" || utf8.RuneCountInString(title) > 120 || utf8.RuneCountInString(body) > 1000 {
		return apperr.BadRequest("messages need a title (max 120 characters) and a body under 1000 characters")
	}
	s.notifyMembers(ctx, leagueID, actor.ID, notify.Message{
		Title: a.league.Name + ": " + title,
		Body:  body,
		Link:  leagueLink(leagueID),
	})
	return nil
}
