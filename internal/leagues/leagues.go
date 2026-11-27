package leagues

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/music"
	"github.com/FizzyGalacticus/bside/internal/notify"
	"github.com/FizzyGalacticus/bside/internal/store"
)

// Resolver turns a pasted link into track metadata.
type Resolver interface {
	Resolve(ctx context.Context, raw string) (*music.Track, error)
}

// Service implements all league operations.
type Service struct {
	db       *store.DB
	resolver Resolver
	notifier notify.Notifier
	log      *slog.Logger
	now      func() time.Time

	// schedMu serializes phase transitions so the background scheduler and
	// user-triggered early advances never race each other.
	schedMu sync.Mutex
}

// NewService builds the league service.
func NewService(db *store.DB, resolver Resolver, notifier notify.Notifier, log *slog.Logger) *Service {
	return &Service{db: db, resolver: resolver, notifier: notifier, log: log, now: time.Now}
}

func (s *Service) unix() int64 { return s.now().Unix() }

// Limits for league settings.
const (
	minPhaseSecs = 5 * 60
	maxPhaseSecs = 60 * 24 * 3600
	maxGapSecs   = 30 * 24 * 3600
	maxRounds    = 200
)

const leagueCols = `l.id, l.name, l.description, l.created_by, l.is_public, l.status, l.indefinite,
	l.submissions_per_user, l.points_per_voter, l.max_points_per_song, l.submission_secs, l.voting_secs,
	l.gap_secs, l.anonymous, l.penalize_no_vote, l.early_advance, l.accepting_requests, l.public_members,
	l.public_standings, l.public_results, l.public_comments, l.started_at, l.finished_at, l.created_at,
	(SELECT COUNT(*) FROM league_members m WHERE m.league_id = l.id),
	COALESCE((SELECT u.display_name FROM league_members m JOIN users u ON u.id = m.user_id
		WHERE m.league_id = l.id AND m.role = 'owner'), '')`

func scanLeague(row rowScanner) (*League, error) {
	var l League
	var createdBy, started, finished sql.NullInt64
	err := row.Scan(&l.ID, &l.Name, &l.Description, &createdBy, &l.IsPublic, &l.Status, &l.Indefinite,
		&l.SubmissionsPerUser, &l.PointsPerVoter, &l.MaxPointsPerSong, &l.SubmissionSecs, &l.VotingSecs,
		&l.GapSecs, &l.Anonymous, &l.PenalizeNoVote, &l.EarlyAdvance, &l.AcceptingRequests, &l.PublicMembers,
		&l.PublicStandings, &l.PublicResults, &l.PublicComments, &started, &finished, &l.CreatedAt,
		&l.MemberCount, &l.OwnerName)
	if err != nil {
		return nil, store.NotFound(err)
	}
	l.CreatedBy, l.StartedAt, l.FinishedAt = nullInt(createdBy), nullInt(started), nullInt(finished)
	return &l, nil
}

func getLeague(ctx context.Context, q store.Querier, id int64) (*League, error) {
	l, err := scanLeague(q.QueryRow(ctx, `SELECT `+leagueCols+` FROM leagues l WHERE l.id = ?`, id))
	if errors.Is(err, store.ErrNotFound) {
		return nil, apperr.NotFound("league not found")
	}
	return l, err
}

func queryLeagues(ctx context.Context, q store.Querier, query string, args ...any) ([]League, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []League{}
	for rows.Next() {
		l, err := scanLeague(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *l)
	}
	return out, rows.Err()
}

func memberRole(ctx context.Context, q store.Querier, leagueID, userID int64) (string, error) {
	var role string
	err := q.QueryRow(ctx, `SELECT role FROM league_members WHERE league_id = ? AND user_id = ?`, leagueID, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return role, err
}

func isHostRole(role string) bool { return role == RoleOwner || role == RoleCohost }

// visitor reports whether the actor is looking at a public league from the
// outside, so the league's visitor settings apply.
func (a access) visitor(actor Actor) bool { return !a.member() && !actor.Admin }

// access describes what an actor may do in a league.
type access struct {
	league  *League
	role    string
	invited bool
}

func (a access) member() bool { return a.role != "" }

func (s *Service) access(ctx context.Context, actor Actor, leagueID int64) (access, error) {
	l, err := getLeague(ctx, s.db, leagueID)
	if err != nil {
		return access{}, err
	}
	role, err := memberRole(ctx, s.db, leagueID, actor.ID)
	if err != nil {
		return access{}, err
	}
	var invited int
	if role == "" {
		if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM invites WHERE league_id = ? AND user_id = ?`,
			leagueID, actor.ID).Scan(&invited); err != nil {
			return access{}, err
		}
	}
	return access{league: l, role: role, invited: invited > 0}, nil
}

// viewable returns the league access, or a 404 if the actor can't see it.
func (s *Service) viewable(ctx context.Context, actor Actor, leagueID int64) (access, error) {
	a, err := s.access(ctx, actor, leagueID)
	if err != nil {
		return a, err
	}
	if !a.league.IsPublic && !a.member() && !a.invited && !actor.Admin {
		return a, apperr.NotFound("league not found")
	}
	return a, nil
}

// memberAccess requires the actor to be a member (or superuser).
func (s *Service) memberAccess(ctx context.Context, actor Actor, leagueID int64) (access, error) {
	a, err := s.viewable(ctx, actor, leagueID)
	if err != nil {
		return a, err
	}
	if !a.member() && !actor.Admin {
		return a, apperr.Forbidden("only league members can do that")
	}
	return a, nil
}

// hostAccess requires the actor to host the league (or be superuser).
func (s *Service) hostAccess(ctx context.Context, actor Actor, leagueID int64) (access, error) {
	a, err := s.viewable(ctx, actor, leagueID)
	if err != nil {
		return a, err
	}
	if !isHostRole(a.role) && !actor.Admin {
		return a, apperr.Forbidden("only league hosts can do that")
	}
	return a, nil
}

func memberIDs(ctx context.Context, q store.Querier, leagueID int64) ([]int64, error) {
	return queryIDs(ctx, q, `SELECT user_id FROM league_members WHERE league_id = ?`, leagueID)
}

func hostIDs(ctx context.Context, q store.Querier, leagueID int64) ([]int64, error) {
	return queryIDs(ctx, q, `SELECT user_id FROM league_members WHERE league_id = ? AND role IN ('owner', 'cohost')`, leagueID)
}

func queryIDs(ctx context.Context, q store.Querier, query string, args ...any) ([]int64, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *Service) notify(ctx context.Context, userIDs []int64, msg notify.Message) {
	if len(userIDs) == 0 || s.notifier == nil {
		return
	}
	if err := s.notifier.Notify(ctx, userIDs, msg); err != nil {
		s.log.Error("send notification", "err", err, "title", msg.Title)
	}
}

func (s *Service) notifyMembers(ctx context.Context, leagueID int64, except int64, msg notify.Message) {
	ids, err := memberIDs(ctx, s.db, leagueID)
	if err != nil {
		s.log.Error("load league members", "league", leagueID, "err", err)
		return
	}
	s.notify(ctx, without(ids, except), msg)
}

func without(ids []int64, id int64) []int64 {
	out := ids[:0:0]
	for _, v := range ids {
		if v != id {
			out = append(out, v)
		}
	}
	return out
}

// LeagueInput carries league settings for create and update. Nil fields are
// left unchanged (or defaulted on create).
type LeagueInput struct {
	Name               *string `json:"name"`
	Description        *string `json:"description"`
	IsPublic           *bool   `json:"isPublic"`
	Indefinite         *bool   `json:"indefinite"`
	SubmissionsPerUser *int    `json:"submissionsPerUser"`
	PointsPerVoter     *int    `json:"pointsPerVoter"`
	MaxPointsPerSong   *int    `json:"maxPointsPerSong"`
	SubmissionSecs     *int64  `json:"submissionSecs"`
	VotingSecs         *int64  `json:"votingSecs"`
	GapSecs            *int64  `json:"gapSecs"`
	Anonymous          *bool   `json:"anonymous"`
	PenalizeNoVote     *bool   `json:"penalizeNoVote"`
	EarlyAdvance       *bool   `json:"earlyAdvance"`
	AcceptingRequests  *bool   `json:"acceptingRequests"`
	PublicMembers      *bool   `json:"publicMembers"`
	PublicStandings    *bool   `json:"publicStandings"`
	PublicResults      *bool   `json:"publicResults"`
	PublicComments     *bool   `json:"publicComments"`

	// Create only.
	Rounds    []RoundInput `json:"rounds"`
	NumRounds int          `json:"numRounds"`

	// Update only: also apply new phase durations to upcoming rounds.
	ApplyToUpcoming bool `json:"applyToUpcoming"`
}

func defaultLeague() League {
	return League{
		Name:               "",
		Status:             LeagueDraft,
		SubmissionsPerUser: 1,
		PointsPerVoter:     10,
		MaxPointsPerSong:   5,
		SubmissionSecs:     3 * 24 * 3600,
		VotingSecs:         2 * 24 * 3600,
		Anonymous:          true,
		PenalizeNoVote:     true,
		EarlyAdvance:       true,
		AcceptingRequests:  true,
		PublicMembers:      true,
		PublicStandings:    true,
		PublicResults:      true,
	}
}

func (in LeagueInput) apply(l *League) error {
	if in.Name != nil {
		l.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		l.Description = strings.TrimSpace(*in.Description)
	}
	setIf(&l.IsPublic, in.IsPublic)
	setIf(&l.Indefinite, in.Indefinite)
	setIf(&l.SubmissionsPerUser, in.SubmissionsPerUser)
	setIf(&l.PointsPerVoter, in.PointsPerVoter)
	setIf(&l.MaxPointsPerSong, in.MaxPointsPerSong)
	setIf(&l.SubmissionSecs, in.SubmissionSecs)
	setIf(&l.VotingSecs, in.VotingSecs)
	setIf(&l.GapSecs, in.GapSecs)
	setIf(&l.Anonymous, in.Anonymous)
	setIf(&l.PenalizeNoVote, in.PenalizeNoVote)
	setIf(&l.EarlyAdvance, in.EarlyAdvance)
	setIf(&l.AcceptingRequests, in.AcceptingRequests)
	setIf(&l.PublicMembers, in.PublicMembers)
	setIf(&l.PublicStandings, in.PublicStandings)
	setIf(&l.PublicResults, in.PublicResults)
	setIf(&l.PublicComments, in.PublicComments)
	return l.validate()
}

func setIf[T any](dst *T, src *T) {
	if src != nil {
		*dst = *src
	}
}

func (l *League) validate() error {
	switch {
	case l.Name == "" || utf8.RuneCountInString(l.Name) > 100:
		return apperr.BadRequest("league name must be 1-100 characters")
	case utf8.RuneCountInString(l.Description) > 5000:
		return apperr.BadRequest("league description is too long")
	case l.SubmissionsPerUser < 1 || l.SubmissionsPerUser > 10:
		return apperr.BadRequest("submissions per user must be between 1 and 10")
	case l.PointsPerVoter < 1 || l.PointsPerVoter > 100:
		return apperr.BadRequest("points per voter must be between 1 and 100")
	case l.MaxPointsPerSong < 1 || l.MaxPointsPerSong > l.PointsPerVoter:
		return apperr.BadRequest("max points per song must be between 1 and the points per voter")
	case l.GapSecs < 0 || l.GapSecs > maxGapSecs:
		return apperr.BadRequest("the gap between rounds must be between 0 and 30 days")
	}
	return validatePhases(l.SubmissionSecs, l.VotingSecs)
}

func validatePhases(sub, vote int64) error {
	if sub < minPhaseSecs || sub > maxPhaseSecs || vote < minPhaseSecs || vote > maxPhaseSecs {
		return apperr.BadRequest("submission and voting windows must be between 5 minutes and 60 days")
	}
	return nil
}

// Create makes a new draft league owned by the actor.
func (s *Service) Create(ctx context.Context, actor Actor, in LeagueInput) (*League, error) {
	l := defaultLeague()
	if err := in.apply(&l); err != nil {
		return nil, err
	}
	rounds := in.Rounds
	if len(rounds) == 0 {
		n := in.NumRounds
		if n <= 0 {
			n = 1
		}
		rounds = make([]RoundInput, n)
	}
	if len(rounds) > maxRounds {
		return nil, apperr.BadRequest("a league can have at most %d rounds", maxRounds)
	}
	now := s.unix()
	var id int64
	err := s.db.InTx(ctx, func(tx store.Querier) error {
		var err error
		id, err = tx.Insert(ctx, `INSERT INTO leagues (name, description, created_by, is_public, status, indefinite,
			submissions_per_user, points_per_voter, max_points_per_song, submission_secs, voting_secs, gap_secs,
			anonymous, penalize_no_vote, early_advance, accepting_requests, public_members, public_standings,
			public_results, public_comments, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			l.Name, l.Description, actor.ID, l.IsPublic, LeagueDraft, l.Indefinite,
			l.SubmissionsPerUser, l.PointsPerVoter, l.MaxPointsPerSong, l.SubmissionSecs, l.VotingSecs, l.GapSecs,
			l.Anonymous, l.PenalizeNoVote, l.EarlyAdvance, l.AcceptingRequests, l.PublicMembers, l.PublicStandings,
			l.PublicResults, l.PublicComments, now)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO league_members (league_id, user_id, role, joined_at) VALUES (?, ?, ?, ?)`,
			id, actor.ID, RoleOwner, now); err != nil {
			return err
		}
		l.ID = id
		for i, ri := range rounds {
			if _, err := insertRound(ctx, tx, &l, i+1, ri, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return getLeague(ctx, s.db, id)
}

// Update changes a league's settings.
func (s *Service) Update(ctx context.Context, actor Actor, leagueID int64, in LeagueInput) (*League, error) {
	a, err := s.hostAccess(ctx, actor, leagueID)
	if err != nil {
		return nil, err
	}
	l := *a.league
	before := l
	if err := in.apply(&l); err != nil {
		return nil, err
	}
	rounds, err := listRounds(ctx, s.db, leagueID)
	if err != nil {
		return nil, err
	}
	for _, r := range rounds {
		if r.Status == RoundVoting && (l.PointsPerVoter != before.PointsPerVoter || l.MaxPointsPerSong != before.MaxPointsPerSong) {
			return nil, apperr.Conflict("point rules can't change while a round is being voted on")
		}
	}
	if l.Indefinite && !before.Indefinite && l.Status == LeagueFinished {
		return nil, apperr.Conflict("this league has already finished")
	}
	err = s.db.InTx(ctx, func(tx store.Querier) error {
		_, err := tx.Exec(ctx, `UPDATE leagues SET name = ?, description = ?, is_public = ?, indefinite = ?,
			submissions_per_user = ?, points_per_voter = ?, max_points_per_song = ?, submission_secs = ?,
			voting_secs = ?, gap_secs = ?, anonymous = ?, penalize_no_vote = ?, early_advance = ?,
			accepting_requests = ?, public_members = ?, public_standings = ?, public_results = ?, public_comments = ?
			WHERE id = ?`,
			l.Name, l.Description, l.IsPublic, l.Indefinite, l.SubmissionsPerUser, l.PointsPerVoter,
			l.MaxPointsPerSong, l.SubmissionSecs, l.VotingSecs, l.GapSecs, l.Anonymous, l.PenalizeNoVote,
			l.EarlyAdvance, l.AcceptingRequests, l.PublicMembers, l.PublicStandings, l.PublicResults,
			l.PublicComments, leagueID)
		if err != nil {
			return err
		}
		if in.ApplyToUpcoming {
			if _, err := tx.Exec(ctx, `UPDATE rounds SET submission_secs = ?, voting_secs = ? WHERE league_id = ? AND status = ?`,
				l.SubmissionSecs, l.VotingSecs, leagueID, RoundUpcoming); err != nil {
				return err
			}
		}
		return s.reschedule(ctx, tx, leagueID)
	})
	if err != nil {
		return nil, err
	}
	return getLeague(ctx, s.db, leagueID)
}

// Delete removes a league entirely (owner or superuser).
func (s *Service) Delete(ctx context.Context, actor Actor, leagueID int64) error {
	a, err := s.viewable(ctx, actor, leagueID)
	if err != nil {
		return err
	}
	if a.role != RoleOwner && !actor.Admin {
		return apperr.Forbidden("only the league owner can delete it")
	}
	_, err = s.db.Exec(ctx, `DELETE FROM leagues WHERE id = ?`, leagueID)
	return err
}

// LeagueSummary is a league plus the viewer's relationship to it.
type LeagueSummary struct {
	League
	MyRole       string `json:"myRole"`
	Requested    bool   `json:"requested"`
	Invited      bool   `json:"invited"`
	CurrentRound *Round `json:"currentRound"`
	NeedsAction  string `json:"needsAction"` // "submit", "vote" or ""
	RoundCount   int    `json:"roundCount"`
	FinishedCnt  int    `json:"finishedRounds"`
}

func (s *Service) summarize(ctx context.Context, actor Actor, ls []League) ([]LeagueSummary, error) {
	out := make([]LeagueSummary, 0, len(ls))
	for _, l := range ls {
		sum := LeagueSummary{League: l}
		var err error
		if sum.MyRole, err = memberRole(ctx, s.db, l.ID, actor.ID); err != nil {
			return nil, err
		}
		var req, inv int
		if err := s.db.QueryRow(ctx, `SELECT
			(SELECT COUNT(*) FROM join_requests WHERE league_id = ? AND user_id = ?),
			(SELECT COUNT(*) FROM invites WHERE league_id = ? AND user_id = ?)`,
			l.ID, actor.ID, l.ID, actor.ID).Scan(&req, &inv); err != nil {
			return nil, err
		}
		sum.Requested, sum.Invited = req > 0, inv > 0
		rounds, err := listRounds(ctx, s.db, l.ID)
		if err != nil {
			return nil, err
		}
		sum.RoundCount = len(rounds)
		for i := range rounds {
			r := &rounds[i]
			if r.Status == RoundFinished {
				sum.FinishedCnt++
			}
			if sum.CurrentRound == nil && r.Status != RoundFinished && l.Status == LeagueActive {
				sum.CurrentRound = r
			}
		}
		if sum.MyRole != "" && sum.CurrentRound != nil {
			if sum.NeedsAction, err = s.needsAction(ctx, &l, sum.CurrentRound, actor.ID); err != nil {
				return nil, err
			}
		}
		out = append(out, sum)
	}
	return out, nil
}

func (s *Service) needsAction(ctx context.Context, l *League, r *Round, userID int64) (string, error) {
	switch r.Status {
	case RoundSubmitting:
		var n int
		err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM submissions WHERE round_id = ? AND user_id = ?`, r.ID, userID).Scan(&n)
		if err != nil || n >= l.SubmissionsPerUser {
			return "", err
		}
		if skipping, err := isSkipping(ctx, s.db, r.ID, userID); err != nil || skipping {
			return "", err
		}
		return "submit", nil
	case RoundVoting:
		var n int
		err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM votes WHERE round_id = ? AND voter_id = ?`, r.ID, userID).Scan(&n)
		if err != nil || n > 0 {
			return "", err
		}
		return "vote", nil
	}
	return "", nil
}

// MyLeagues lists leagues the actor belongs to.
func (s *Service) MyLeagues(ctx context.Context, actor Actor) ([]LeagueSummary, error) {
	ls, err := queryLeagues(ctx, s.db, `SELECT `+leagueCols+` FROM leagues l
		JOIN league_members me ON me.league_id = l.id AND me.user_id = ?
		ORDER BY CASE l.status WHEN 'active' THEN 0 WHEN 'draft' THEN 1 ELSE 2 END, l.created_at DESC`, actor.ID)
	if err != nil {
		return nil, err
	}
	return s.summarize(ctx, actor, ls)
}

// SearchPublic finds public leagues by name or description.
func (s *Service) SearchPublic(ctx context.Context, actor Actor, q string, limit, offset int) ([]LeagueSummary, error) {
	like := "%" + strings.ToLower(strings.TrimSpace(q)) + "%"
	ls, err := queryLeagues(ctx, s.db, `SELECT `+leagueCols+` FROM leagues l
		WHERE l.is_public = ? AND (LOWER(l.name) LIKE ? OR LOWER(l.description) LIKE ?)
		ORDER BY CASE l.status WHEN 'active' THEN 0 WHEN 'draft' THEN 1 ELSE 2 END, l.created_at DESC
		LIMIT ? OFFSET ?`, true, like, like, limit, offset)
	if err != nil {
		return nil, err
	}
	return s.summarize(ctx, actor, ls)
}

// AdminList lists every league (superuser only).
func (s *Service) AdminList(ctx context.Context, actor Actor, q string, limit, offset int) ([]LeagueSummary, error) {
	if !actor.Admin {
		return nil, apperr.Forbidden("superuser only")
	}
	like := "%" + strings.ToLower(strings.TrimSpace(q)) + "%"
	ls, err := queryLeagues(ctx, s.db, `SELECT `+leagueCols+` FROM leagues l WHERE LOWER(l.name) LIKE ?
		ORDER BY l.created_at DESC LIMIT ? OFFSET ?`, like, limit, offset)
	if err != nil {
		return nil, err
	}
	return s.summarize(ctx, actor, ls)
}

// LeagueDetail is everything the league page needs.
type LeagueDetail struct {
	LeagueSummary
	CanHost   bool        `json:"canHost"`
	Visitor   bool        `json:"visitor"` // viewing a public league from outside
	Rounds    []Round     `json:"rounds"`
	Members   []Member    `json:"members"`
	Standings []Standing  `json:"standings"`
	Requests  []JoinReq   `json:"requests,omitempty"`
	Prompt    *HostPrompt `json:"prompt,omitempty"`
	Invites   []InviteRef `json:"invites,omitempty"`
}

// Get returns the league page data.
func (s *Service) Get(ctx context.Context, actor Actor, leagueID int64) (*LeagueDetail, error) {
	a, err := s.viewable(ctx, actor, leagueID)
	if err != nil {
		return nil, err
	}
	sums, err := s.summarize(ctx, actor, []League{*a.league})
	if err != nil {
		return nil, err
	}
	d := &LeagueDetail{LeagueSummary: sums[0], CanHost: isHostRole(a.role) || actor.Admin, Visitor: a.visitor(actor),
		Members: []Member{}, Standings: []Standing{}}
	if d.Rounds, err = listRounds(ctx, s.db, leagueID); err != nil {
		return nil, err
	}
	if !d.Visitor || a.league.PublicMembers {
		if d.Members, err = s.members(ctx, leagueID); err != nil {
			return nil, err
		}
	}
	if !d.Visitor || a.league.PublicStandings {
		res, err := s.leagueResults(ctx, a.league)
		if err != nil {
			return nil, err
		}
		d.Standings = res.Standings
	}
	if d.CanHost {
		if d.Requests, err = s.joinRequests(ctx, leagueID); err != nil {
			return nil, err
		}
		if d.Invites, err = s.pendingInvites(ctx, leagueID); err != nil {
			return nil, err
		}
		if d.Prompt, err = s.hostPrompt(ctx, a.league, d.Rounds); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// Start activates a draft league; the first round opens at startAt (or now).
func (s *Service) Start(ctx context.Context, actor Actor, leagueID int64, startAt *int64) (*League, error) {
	a, err := s.hostAccess(ctx, actor, leagueID)
	if err != nil {
		return nil, err
	}
	if a.league.Status != LeagueDraft {
		return nil, apperr.Conflict("this league has already started")
	}
	rounds, err := listRounds(ctx, s.db, leagueID)
	if err != nil {
		return nil, err
	}
	if len(rounds) == 0 {
		return nil, apperr.BadRequest("add at least one round before starting")
	}
	start := s.unix()
	if startAt != nil && *startAt > start {
		start = *startAt
	}
	s.schedMu.Lock()
	err = s.db.InTx(ctx, func(tx store.Querier) error {
		if _, err := tx.Exec(ctx, `UPDATE leagues SET status = ?, started_at = ? WHERE id = ?`, LeagueActive, start, leagueID); err != nil {
			return err
		}
		return s.reschedule(ctx, tx, leagueID)
	})
	s.schedMu.Unlock()
	if err != nil {
		return nil, err
	}
	s.notifyMembers(ctx, leagueID, actor.ID, notify.Message{
		Title: a.league.Name + " has started",
		Body:  "The first round opens " + relative(start, s.unix()) + ".",
		Link:  leagueLink(leagueID),
	})
	if err := s.AdvanceLeague(ctx, leagueID); err != nil {
		return nil, err
	}
	return getLeague(ctx, s.db, leagueID)
}

// End finishes a league early (useful for indefinite leagues).
func (s *Service) End(ctx context.Context, actor Actor, leagueID int64) error {
	a, err := s.hostAccess(ctx, actor, leagueID)
	if err != nil {
		return err
	}
	if a.league.Status == LeagueFinished {
		return apperr.Conflict("this league has already finished")
	}
	rounds, err := listRounds(ctx, s.db, leagueID)
	if err != nil {
		return err
	}
	for _, r := range rounds {
		if r.Active() {
			return apperr.Conflict("finish or delete the current round (%q) first", r.Title)
		}
	}
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	err = s.db.InTx(ctx, func(tx store.Querier) error {
		if _, err := tx.Exec(ctx, `DELETE FROM rounds WHERE league_id = ? AND status = ?`, leagueID, RoundUpcoming); err != nil {
			return err
		}
		return s.finishLeague(ctx, tx, leagueID)
	})
	if err != nil {
		return err
	}
	s.announceLeagueFinished(ctx, leagueID)
	return nil
}

func leagueLink(id int64) string { return "#/l/" + itoa(id) }
func roundLink(id int64) string  { return "#/r/" + itoa(id) }
