package leagues

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/notify"
	"github.com/FizzyGalacticus/bside/internal/store"
)

const roundCols = `id, league_id, seq, title, description, status, submission_secs, voting_secs,
	opens_at, submissions_due_at, votes_due_at, reminded_sub, reminded_vote, created_at,
	ready_sub_notified, ready_vote_notified`

func scanRound(row rowScanner) (*Round, error) {
	var r Round
	var opens, subDue, voteDue sql.NullInt64
	err := row.Scan(&r.ID, &r.LeagueID, &r.Seq, &r.Title, &r.Description, &r.Status, &r.SubmissionSecs,
		&r.VotingSecs, &opens, &subDue, &voteDue, &r.RemindedSub, &r.RemindedVote, &r.CreatedAt,
		&r.ReadySub, &r.ReadyVote)
	if err != nil {
		return nil, store.NotFound(err)
	}
	r.OpensAt, r.SubmissionsDueAt, r.VotesDueAt = nullInt(opens), nullInt(subDue), nullInt(voteDue)
	return &r, nil
}

func getRound(ctx context.Context, q store.Querier, id int64) (*Round, error) {
	r, err := scanRound(q.QueryRow(ctx, `SELECT `+roundCols+` FROM rounds WHERE id = ?`, id))
	if errors.Is(err, store.ErrNotFound) {
		return nil, apperr.NotFound("round not found")
	}
	return r, err
}

func listRounds(ctx context.Context, q store.Querier, leagueID int64) ([]Round, error) {
	rows, err := q.Query(ctx, `SELECT `+roundCols+` FROM rounds WHERE league_id = ? ORDER BY seq, id`, leagueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Round{}
	for rows.Next() {
		r, err := scanRound(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// RoundInput carries round settings. Nil fields are unchanged/defaulted.
type RoundInput struct {
	Title          *string `json:"title"`
	Description    *string `json:"description"`
	SubmissionSecs *int64  `json:"submissionSecs"`
	VotingSecs     *int64  `json:"votingSecs"`
}

func (in RoundInput) apply(r *Round) error {
	if in.Title != nil {
		r.Title = strings.TrimSpace(*in.Title)
	}
	if in.Description != nil {
		r.Description = strings.TrimSpace(*in.Description)
	}
	setIf(&r.SubmissionSecs, in.SubmissionSecs)
	setIf(&r.VotingSecs, in.VotingSecs)
	if r.Title == "" || utf8.RuneCountInString(r.Title) > 120 {
		return apperr.BadRequest("round titles must be 1-120 characters")
	}
	if utf8.RuneCountInString(r.Description) > 5000 {
		return apperr.BadRequest("round description is too long")
	}
	return validatePhases(r.SubmissionSecs, r.VotingSecs)
}

func insertRound(ctx context.Context, tx store.Querier, l *League, seq int, in RoundInput, now int64) (int64, error) {
	r := Round{Title: fmt.Sprintf("Round %d", seq), SubmissionSecs: l.SubmissionSecs, VotingSecs: l.VotingSecs}
	if err := in.apply(&r); err != nil {
		return 0, err
	}
	return tx.Insert(ctx, `INSERT INTO rounds (league_id, seq, title, description, status, submission_secs, voting_secs,
		reminded_sub, reminded_vote, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		l.ID, seq, r.Title, r.Description, RoundUpcoming, r.SubmissionSecs, r.VotingSecs, false, false, now)
}

// planSchedule assigns open/due times to upcoming rounds so that each one
// starts `gap` seconds after the previous round's voting closes. Rounds that
// have already opened keep their times. rounds must be ordered by seq.
func planSchedule(rounds []Round, startedAt *int64, gap, now int64) {
	var prevEnd *int64
	for i := range rounds {
		r := &rounds[i]
		if r.Status != RoundUpcoming {
			prevEnd = r.VotesDueAt
			continue
		}
		if startedAt == nil {
			r.OpensAt, r.SubmissionsDueAt, r.VotesDueAt = nil, nil, nil
			continue
		}
		base := *startedAt
		if prevEnd != nil {
			base = *prevEnd + gap
		}
		base = max(base, now)
		r.OpensAt = new(base)
		r.SubmissionsDueAt = new(base + r.SubmissionSecs)
		r.VotesDueAt = new(base + r.SubmissionSecs + r.VotingSecs)
		prevEnd = r.VotesDueAt
	}
}

// reschedule renumbers rounds and recomputes upcoming round times.
func (s *Service) reschedule(ctx context.Context, tx store.Querier, leagueID int64) error {
	l, err := getLeague(ctx, tx, leagueID)
	if err != nil {
		return err
	}
	rounds, err := listRounds(ctx, tx, leagueID)
	if err != nil {
		return err
	}
	startedAt := l.StartedAt
	if l.Status == LeagueDraft {
		startedAt = nil
	}
	planSchedule(rounds, startedAt, l.GapSecs, s.unix())
	for i, r := range rounds {
		if _, err := tx.Exec(ctx, `UPDATE rounds SET seq = ?, opens_at = ?, submissions_due_at = ?, votes_due_at = ? WHERE id = ?`,
			i+1, r.OpensAt, r.SubmissionsDueAt, r.VotesDueAt, r.ID); err != nil {
			return err
		}
	}
	return nil
}

// roundAccess loads a round and checks the actor's league access.
func (s *Service) roundAccess(ctx context.Context, actor Actor, roundID int64, host bool) (*Round, access, error) {
	r, err := getRound(ctx, s.db, roundID)
	if err != nil {
		return nil, access{}, err
	}
	var a access
	if host {
		a, err = s.hostAccess(ctx, actor, r.LeagueID)
	} else {
		a, err = s.memberAccess(ctx, actor, r.LeagueID)
	}
	return r, a, err
}

// AddRound appends a round to a league.
func (s *Service) AddRound(ctx context.Context, actor Actor, leagueID int64, in RoundInput) (*Round, error) {
	rounds, err := s.AddRounds(ctx, actor, leagueID, []RoundInput{in})
	if err != nil {
		return nil, err
	}
	return &rounds[0], nil
}

// AddRounds appends several rounds to a league, in order, and returns the
// new rounds. Durations default to the league's windows.
func (s *Service) AddRounds(ctx context.Context, actor Actor, leagueID int64, ins []RoundInput) ([]Round, error) {
	a, err := s.hostAccess(ctx, actor, leagueID)
	if err != nil {
		return nil, err
	}
	if a.league.Status == LeagueFinished {
		return nil, apperr.Conflict("this league has finished")
	}
	if len(ins) == 0 {
		return nil, apperr.BadRequest("pick at least one round")
	}
	var ids []int64
	s.schedMu.Lock()
	err = s.db.InTx(ctx, func(tx store.Querier) error {
		var count int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM rounds WHERE league_id = ?`, leagueID).Scan(&count); err != nil {
			return err
		}
		if count+len(ins) > maxRounds {
			return apperr.BadRequest("a league can have at most %d rounds", maxRounds)
		}
		for i, in := range ins {
			id, err := insertRound(ctx, tx, a.league, count+i+1, in, s.unix())
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return s.reschedule(ctx, tx, leagueID)
	})
	s.schedMu.Unlock()
	if err != nil {
		return nil, err
	}
	if err := s.AdvanceLeague(ctx, leagueID); err != nil {
		return nil, err
	}
	out := make([]Round, 0, len(ids))
	for _, id := range ids {
		r, err := getRound(ctx, s.db, id)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, nil
}

// CopyRounds copies the themes of rounds from leagues the actor can see into
// a league they host. The copies use the target league's windows.
func (s *Service) CopyRounds(ctx context.Context, actor Actor, leagueID int64, roundIDs []int64) ([]Round, error) {
	if len(roundIDs) > maxRounds {
		return nil, apperr.BadRequest("that's too many rounds to copy at once")
	}
	var ins []RoundInput
	for _, id := range roundIDs {
		src, err := getRound(ctx, s.db, id)
		if err != nil {
			return nil, err
		}
		if _, err := s.viewable(ctx, actor, src.LeagueID); err != nil {
			return nil, apperr.NotFound("round not found")
		}
		ins = append(ins, RoundInput{Title: new(src.Title), Description: new(src.Description)})
	}
	return s.AddRounds(ctx, actor, leagueID, ins)
}

// UpdateRound edits a round. Phase lengths can only change before it opens;
// use Push to move deadlines of an open round.
func (s *Service) UpdateRound(ctx context.Context, actor Actor, roundID int64, in RoundInput) (*Round, error) {
	r, _, err := s.roundAccess(ctx, actor, roundID, true)
	if err != nil {
		return nil, err
	}
	if r.Status != RoundUpcoming &&
		((in.SubmissionSecs != nil && *in.SubmissionSecs != r.SubmissionSecs) ||
			(in.VotingSecs != nil && *in.VotingSecs != r.VotingSecs)) {
		return nil, apperr.Conflict("this round has already opened; push its deadlines instead")
	}
	if err := in.apply(r); err != nil {
		return nil, err
	}
	s.schedMu.Lock()
	err = s.db.InTx(ctx, func(tx store.Querier) error {
		if _, err := tx.Exec(ctx, `UPDATE rounds SET title = ?, description = ?, submission_secs = ?, voting_secs = ? WHERE id = ?`,
			r.Title, r.Description, r.SubmissionSecs, r.VotingSecs, r.ID); err != nil {
			return err
		}
		return s.reschedule(ctx, tx, r.LeagueID)
	})
	s.schedMu.Unlock()
	if err != nil {
		return nil, err
	}
	return getRound(ctx, s.db, roundID)
}

// DeleteRound removes a round. Hosts may delete upcoming rounds; the
// superuser may delete any round.
func (s *Service) DeleteRound(ctx context.Context, actor Actor, roundID int64) error {
	r, _, err := s.roundAccess(ctx, actor, roundID, true)
	if err != nil {
		return err
	}
	if r.Status != RoundUpcoming && !actor.Admin {
		return apperr.Conflict("only upcoming rounds can be deleted")
	}
	s.schedMu.Lock()
	err = s.db.InTx(ctx, func(tx store.Querier) error {
		if _, err := tx.Exec(ctx, `DELETE FROM rounds WHERE id = ?`, roundID); err != nil {
			return err
		}
		return s.reschedule(ctx, tx, r.LeagueID)
	})
	s.schedMu.Unlock()
	if err != nil {
		return err
	}
	return s.AdvanceLeague(ctx, r.LeagueID)
}

// Reorder sets the order of a league's upcoming rounds. ids must contain
// exactly the upcoming round ids; rounds that have opened stay in place.
func (s *Service) Reorder(ctx context.Context, actor Actor, leagueID int64, ids []int64) ([]Round, error) {
	if _, err := s.hostAccess(ctx, actor, leagueID); err != nil {
		return nil, err
	}
	s.schedMu.Lock()
	err := s.db.InTx(ctx, func(tx store.Querier) error {
		rounds, err := listRounds(ctx, tx, leagueID)
		if err != nil {
			return err
		}
		upcoming := map[int64]bool{}
		fixed := 0
		for _, r := range rounds {
			if r.Status == RoundUpcoming {
				upcoming[r.ID] = true
			} else {
				fixed++
			}
		}
		if len(ids) != len(upcoming) {
			return apperr.BadRequest("the new order must list every upcoming round exactly once")
		}
		for i, id := range ids {
			if !upcoming[id] {
				return apperr.BadRequest("only upcoming rounds can be reordered")
			}
			delete(upcoming, id)
			if _, err := tx.Exec(ctx, `UPDATE rounds SET seq = ? WHERE id = ?`, fixed+i+1, id); err != nil {
				return err
			}
		}
		return s.reschedule(ctx, tx, leagueID)
	})
	s.schedMu.Unlock()
	if err != nil {
		return nil, err
	}
	return listRounds(ctx, s.db, leagueID)
}

// Push moves a round's submission or voting deadline by delta seconds
// (negative pulls it in). Later rounds shift to match.
func (s *Service) Push(ctx context.Context, actor Actor, roundID int64, phase string, delta int64) (*Round, error) {
	r, a, err := s.roundAccess(ctx, actor, roundID, true)
	if err != nil {
		return nil, err
	}
	if delta == 0 || delta > maxPhaseSecs || delta < -maxPhaseSecs {
		return nil, apperr.BadRequest("choose an amount of time to push by")
	}
	now := s.unix()
	s.schedMu.Lock()
	err = s.db.InTx(ctx, func(tx store.Querier) error {
		r, err = getRound(ctx, tx, roundID) // re-read under the lock
		if err != nil {
			return err
		}
		if err := applyPush(r, phase, delta, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE rounds SET submission_secs = ?, voting_secs = ?, submissions_due_at = ?,
			votes_due_at = ?, reminded_sub = ?, reminded_vote = ? WHERE id = ?`,
			r.SubmissionSecs, r.VotingSecs, r.SubmissionsDueAt, r.VotesDueAt, r.RemindedSub, r.RemindedVote, r.ID); err != nil {
			return err
		}
		return s.reschedule(ctx, tx, r.LeagueID)
	})
	s.schedMu.Unlock()
	if err != nil {
		return nil, err
	}
	if r.Active() {
		what, due := "Submissions", r.SubmissionsDueAt
		if phase == RoundVoting {
			what, due = "Voting", r.VotesDueAt
		}
		verb := "extended"
		if delta < 0 {
			verb = "moved up"
		}
		s.notifyMembers(ctx, r.LeagueID, actor.ID, notify.Message{
			Title: fmt.Sprintf("%s: deadline %s", a.league.Name, verb),
			Body:  fmt.Sprintf("%s for %q now close %s.", what, r.Title, relative(*due, now)),
			Link:  roundLink(r.ID),
		})
	}
	return getRound(ctx, s.db, roundID)
}

// applyPush mutates r's schedule for a push of delta seconds.
func applyPush(r *Round, phase string, delta, now int64) error {
	if phase != RoundSubmitting && phase != RoundVoting {
		return apperr.BadRequest("phase must be %q or %q", RoundSubmitting, RoundVoting)
	}
	switch r.Status {
	case RoundFinished:
		return apperr.Conflict("this round has already finished")
	case RoundUpcoming:
		if phase == RoundSubmitting {
			r.SubmissionSecs += delta
		} else {
			r.VotingSecs += delta
		}
		return validatePhases(r.SubmissionSecs, r.VotingSecs)
	case RoundVoting:
		if phase == RoundSubmitting {
			return apperr.Conflict("submissions have already closed for this round")
		}
	}
	if phase == RoundSubmitting {
		*r.SubmissionsDueAt += delta
		if *r.SubmissionsDueAt <= now {
			return apperr.BadRequest("that would put the submission deadline in the past; use \"advance\" to close it now")
		}
		r.RemindedSub = r.RemindedSub && delta < 0
	}
	// The voting window always follows the submission deadline, so pushing
	// submissions also pushes voting.
	*r.VotesDueAt += delta
	if *r.VotesDueAt <= now || *r.VotesDueAt <= *r.SubmissionsDueAt {
		return apperr.BadRequest("that would put the voting deadline in the past; use \"advance\" to close it now")
	}
	r.RemindedVote = r.RemindedVote && delta < 0
	return nil
}

// Advance moves a round into its next phase right now.
func (s *Service) Advance(ctx context.Context, actor Actor, roundID int64) (*Round, error) {
	r, a, err := s.roundAccess(ctx, actor, roundID, true)
	if err != nil {
		return nil, err
	}
	if a.league.Status != LeagueActive {
		return nil, apperr.Conflict("start the league first")
	}
	now := s.unix()
	var query string
	switch r.Status {
	case RoundUpcoming:
		rounds, err := listRounds(ctx, s.db, r.LeagueID)
		if err != nil {
			return nil, err
		}
		for _, other := range rounds {
			if other.ID != r.ID && other.Status != RoundFinished && other.Seq < r.Seq {
				return nil, apperr.Conflict("earlier rounds must finish first; reorder the rounds to open this one next")
			}
		}
		query = `UPDATE rounds SET opens_at = ? WHERE id = ?`
	case RoundSubmitting:
		query = `UPDATE rounds SET submissions_due_at = ? WHERE id = ?`
	case RoundVoting:
		query = `UPDATE rounds SET votes_due_at = ? WHERE id = ?`
	default:
		return nil, apperr.Conflict("this round has already finished")
	}
	s.schedMu.Lock()
	_, err = s.db.Exec(ctx, query, now, roundID)
	s.schedMu.Unlock()
	if err != nil {
		return nil, err
	}
	if err := s.AdvanceLeague(ctx, r.LeagueID); err != nil {
		return nil, err
	}
	return getRound(ctx, s.db, roundID)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// relative renders a timestamp as "now" / "in 2 days, 3 hours".
func relative(ts, now int64) string {
	d := ts - now
	if d < 60 {
		return "now"
	}
	return "in " + humanDuration(d)
}

func humanDuration(secs int64) string {
	days, hours, mins := secs/86400, secs%86400/3600, secs%3600/60
	plural := func(n int64, unit string) string {
		if n == 1 {
			return "1 " + unit
		}
		return strconv.FormatInt(n, 10) + " " + unit + "s"
	}
	switch {
	case days > 0 && hours > 0:
		return plural(days, "day") + ", " + plural(hours, "hour")
	case days > 0:
		return plural(days, "day")
	case hours > 0 && mins > 0:
		return plural(hours, "hour") + ", " + plural(mins, "minute")
	case hours > 0:
		return plural(hours, "hour")
	}
	return plural(max(mins, 1), "minute")
}
