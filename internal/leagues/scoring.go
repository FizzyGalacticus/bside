package leagues

import (
	"context"
	"sort"

	"github.com/FizzyGalacticus/bside/internal/store"
)

type ballotVote struct {
	VoterID      int64
	SubmissionID int64
	Points       int
}

type subRef struct {
	ID     int64
	UserID int64
}

// SubScore is the outcome for one submission in a finished round.
type SubScore struct {
	SubmissionID int64 `json:"submissionId"`
	UserID       int64 `json:"-"`
	RawPoints    int   `json:"rawPoints"`
	Points       int   `json:"points"`
	Penalized    bool  `json:"penalized"` // submitter didn't vote
	Voters       int   `json:"voters"`
	Rank         int   `json:"rank"`
}

// UserScore is a player's total for one round.
type UserScore struct {
	UserID int64 `json:"userId"`
	Points int   `json:"points"`
	Rank   int   `json:"rank"`
}

// scoreRound totals the votes of a round. Players who submitted but didn't
// vote score zero when penalize is set (unless there was nobody else to vote
// for). Ranks use standard competition ranking (1, 1, 3).
func scoreRound(subs []subRef, votes []ballotVote, penalize bool) ([]SubScore, []UserScore) {
	voted := map[int64]bool{}
	raw := map[int64]int{}
	voters := map[int64]int{}
	for _, v := range votes {
		voted[v.VoterID] = true
		raw[v.SubmissionID] += v.Points
		voters[v.SubmissionID]++
	}
	hasOthers := map[int64]bool{}
	for _, a := range subs {
		for _, b := range subs {
			if a.UserID != b.UserID {
				hasOthers[a.UserID] = true
			}
		}
	}
	scores := make([]SubScore, len(subs))
	userTotals := map[int64]int{}
	for i, sub := range subs {
		sc := SubScore{SubmissionID: sub.ID, UserID: sub.UserID, RawPoints: raw[sub.ID], Points: raw[sub.ID], Voters: voters[sub.ID]}
		if penalize && !voted[sub.UserID] && hasOthers[sub.UserID] {
			sc.Penalized, sc.Points = true, 0
		}
		scores[i] = sc
		userTotals[sub.UserID] += sc.Points
	}
	sort.SliceStable(scores, func(i, j int) bool {
		if scores[i].Points != scores[j].Points {
			return scores[i].Points > scores[j].Points
		}
		return scores[i].RawPoints > scores[j].RawPoints
	})
	for i := range scores {
		scores[i].Rank = i + 1
		if i > 0 && scores[i].Points == scores[i-1].Points {
			scores[i].Rank = scores[i-1].Rank
		}
	}
	users := make([]UserScore, 0, len(userTotals))
	for uid, pts := range userTotals {
		users = append(users, UserScore{UserID: uid, Points: pts})
	}
	rankUsers(users)
	return scores, users
}

func rankUsers(users []UserScore) {
	sort.Slice(users, func(i, j int) bool {
		if users[i].Points != users[j].Points {
			return users[i].Points > users[j].Points
		}
		return users[i].UserID < users[j].UserID
	})
	for i := range users {
		users[i].Rank = i + 1
		if i > 0 && users[i].Points == users[i-1].Points {
			users[i].Rank = users[i-1].Rank
		}
	}
}

// RoundResult is the scored outcome of one finished round.
type RoundResult struct {
	Round Round
	Subs  []SubScore
	Users []UserScore
}

// Standing is a player's position in a league.
type Standing struct {
	User         UserRef `json:"user"`
	Points       int     `json:"points"`
	Rank         int     `json:"rank"`
	RoundsPlayed int     `json:"roundsPlayed"`
	RoundWins    int     `json:"roundWins"`
	Member       bool    `json:"member"`
}

// LeagueResults holds every finished round's scores and the standings.
type LeagueResults struct {
	Rounds    []RoundResult
	Standings []Standing
}

func (s *Service) leagueResults(ctx context.Context, l *League) (*LeagueResults, error) {
	rounds, err := listRounds(ctx, s.db, l.ID)
	if err != nil {
		return nil, err
	}
	subsByRound := map[int64][]subRef{}
	rows, err := s.db.Query(ctx, `SELECT s.round_id, s.id, s.user_id FROM submissions s
		JOIN rounds r ON r.id = s.round_id WHERE r.league_id = ? AND r.status = ?`, l.ID, RoundFinished)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var rid int64
		var sr subRef
		if err := rows.Scan(&rid, &sr.ID, &sr.UserID); err != nil {
			rows.Close()
			return nil, err
		}
		subsByRound[rid] = append(subsByRound[rid], sr)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	votesByRound := map[int64][]ballotVote{}
	rows, err = s.db.Query(ctx, `SELECT v.round_id, v.voter_id, v.submission_id, v.points FROM votes v
		JOIN rounds r ON r.id = v.round_id WHERE r.league_id = ? AND r.status = ?`, l.ID, RoundFinished)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var rid int64
		var v ballotVote
		if err := rows.Scan(&rid, &v.VoterID, &v.SubmissionID, &v.Points); err != nil {
			rows.Close()
			return nil, err
		}
		votesByRound[rid] = append(votesByRound[rid], v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	res := &LeagueResults{}
	totals := map[int64]*Standing{}
	members, err := s.members(ctx, l.ID)
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		totals[m.ID] = &Standing{User: m.UserRef, Member: true}
	}
	for _, r := range rounds {
		if r.Status != RoundFinished {
			continue
		}
		subs, users := scoreRound(subsByRound[r.ID], votesByRound[r.ID], l.PenalizeNoVote)
		res.Rounds = append(res.Rounds, RoundResult{Round: r, Subs: subs, Users: users})
		for _, u := range users {
			st, ok := totals[u.UserID]
			if !ok {
				ref, err := s.userRef(ctx, u.UserID)
				if err != nil {
					continue
				}
				st = &Standing{User: ref}
				totals[u.UserID] = st
			}
			st.Points += u.Points
			st.RoundsPlayed++
			if u.Rank == 1 && u.Points > 0 {
				st.RoundWins++
			}
		}
	}
	scores := make([]UserScore, 0, len(totals))
	for uid, st := range totals {
		scores = append(scores, UserScore{UserID: uid, Points: st.Points})
	}
	rankUsers(scores)
	for _, sc := range scores {
		st := totals[sc.UserID]
		st.Rank = sc.Rank
		res.Standings = append(res.Standings, *st)
	}
	return res, nil
}

// loadVotes returns all ballots cast in a round.
func loadVotes(ctx context.Context, q store.Querier, roundID int64) ([]ballotVote, error) {
	rows, err := q.Query(ctx, `SELECT voter_id, submission_id, points FROM votes WHERE round_id = ?`, roundID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ballotVote
	for rows.Next() {
		var v ballotVote
		if err := rows.Scan(&v.VoterID, &v.SubmissionID, &v.Points); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
