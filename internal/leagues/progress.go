package leagues

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"math/big"

	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/store"
)

// progress summarizes who has done what in a round.
type progress struct {
	submitted    map[int64]int  // user -> songs submitted
	voted        map[int64]int  // user -> songs voted for
	skipped      map[int64]bool // users sitting the round out
	active       []int64        // members who aren't skipping
	voters       []int64        // players allowed to vote: submitted every song
	autoReady    []int64        // players whose auto-submit drafts cover what's left
	allSubmitted bool           // every active member used all their submissions
	allVoted     bool           // every allowed voter has voted
}

func loadProgress(ctx context.Context, q store.Querier, l *League, r *Round, members []int64) (*progress, error) {
	p := &progress{skipped: map[int64]bool{}}
	var err error
	if p.submitted, err = countsByUser(ctx, q, `SELECT user_id, COUNT(*) FROM submissions WHERE round_id = ? GROUP BY user_id`, r.ID); err != nil {
		return nil, err
	}
	if p.voted, err = countsByUser(ctx, q, `SELECT voter_id, COUNT(*) FROM votes WHERE round_id = ? GROUP BY voter_id`, r.ID); err != nil {
		return nil, err
	}
	skips, err := queryIDs(ctx, q, `SELECT user_id FROM round_skips WHERE round_id = ?`, r.ID)
	if err != nil {
		return nil, err
	}
	for _, id := range skips {
		p.skipped[id] = true
	}
	drafts := map[int64]int{}
	if r.Status == RoundSubmitting {
		if drafts, err = autoSubmitCounts(ctx, q, r.ID); err != nil {
			return nil, err
		}
	}
	p.allSubmitted = len(members) > 0
	for _, m := range members {
		if p.skipped[m] {
			continue
		}
		p.active = append(p.active, m)
		missing := l.SubmissionsPerUser - p.submitted[m]
		if missing > 0 && drafts[m] >= missing {
			// Their drafts go in when submissions close, so they count as in.
			p.autoReady = append(p.autoReady, m)
			continue
		}
		p.allSubmitted = p.allSubmitted && missing <= 0
	}
	for uid, n := range p.submitted {
		if n >= l.SubmissionsPerUser {
			p.voters = append(p.voters, uid)
		}
	}
	p.allVoted = len(p.voters) > 0
	for _, uid := range p.voters {
		p.allVoted = p.allVoted && p.voted[uid] > 0
	}
	return p, nil
}

// SetSkip lets a player sit out (or rejoin) a round that hasn't closed
// submissions yet.
func (s *Service) SetSkip(ctx context.Context, actor Actor, roundID int64, skip bool) error {
	r, a, err := s.roundAccess(ctx, actor, roundID, false)
	if err != nil {
		return err
	}
	if !a.member() {
		return apperr.Forbidden("only league members can do that")
	}
	if r.Status != RoundUpcoming && r.Status != RoundSubmitting {
		return apperr.Conflict("submissions for this round have already closed")
	}
	if !skip {
		_, err := s.db.Exec(ctx, `DELETE FROM round_skips WHERE round_id = ? AND user_id = ?`, roundID, actor.ID)
		return err
	}
	var mine int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM submissions WHERE round_id = ? AND user_id = ?`, roundID, actor.ID).Scan(&mine); err != nil {
		return err
	}
	if mine > 0 {
		return apperr.Conflict("withdraw your song first if you want to skip this round")
	}
	_, err = s.db.Exec(ctx, `INSERT INTO round_skips (round_id, user_id, created_at) VALUES (?, ?, ?)`, roundID, actor.ID, s.unix())
	if err != nil && !store.IsUniqueViolation(err) {
		return err
	}
	// Skipping may mean everyone else is already in.
	return s.AdvanceLeague(ctx, r.LeagueID)
}

func isSkipping(ctx context.Context, q store.Querier, roundID, userID int64) (bool, error) {
	var one int
	err := q.QueryRow(ctx, `SELECT 1 FROM round_skips WHERE round_id = ? AND user_id = ?`, roundID, userID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// HostPrompt suggests an early move to the league's hosts.
type HostPrompt struct {
	Kind       string `json:"kind"` // "startVoting", "showResults" or "startNext"
	RoundID    int64  `json:"roundId"`
	RoundTitle string `json:"roundTitle"`
	OpensAt    *int64 `json:"opensAt,omitempty"`
}

// hostPrompt returns what the hosts could do early right now, if anything:
// start voting once everyone has submitted, show results once every
// submitter has voted, or open the next round before its scheduled time.
func (s *Service) hostPrompt(ctx context.Context, l *League, rounds []Round) (*HostPrompt, error) {
	if l.Status != LeagueActive {
		return nil, nil
	}
	var r *Round
	for i := range rounds {
		if rounds[i].Status != RoundFinished {
			r = &rounds[i]
			break
		}
	}
	if r == nil {
		return nil, nil
	}
	prompt := &HostPrompt{RoundID: r.ID, RoundTitle: r.Title, OpensAt: r.OpensAt}
	if r.Status == RoundUpcoming {
		if r.OpensAt != nil && *r.OpensAt > s.unix() {
			prompt.Kind = "startNext"
			return prompt, nil
		}
		return nil, nil
	}
	members, err := memberIDs(ctx, s.db, l.ID)
	if err != nil {
		return nil, err
	}
	p, err := loadProgress(ctx, s.db, l, r, members)
	if err != nil {
		return nil, err
	}
	switch {
	case r.Status == RoundSubmitting && p.allSubmitted:
		prompt.Kind = "startVoting"
	case r.Status == RoundVoting && p.allVoted:
		prompt.Kind = "showResults"
	default:
		return nil, nil
	}
	return prompt, nil
}

// shufflePlaylist gives a round's songs a fresh, cryptographically random
// order when voting opens, so the order says nothing about who submitted
// when. Everyone sees the same order.
func shufflePlaylist(ctx context.Context, q store.Querier, roundID int64) error {
	ids, err := queryIDs(ctx, q, `SELECT id FROM submissions WHERE round_id = ?`, roundID)
	if err != nil {
		return err
	}
	for i := len(ids) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return err
		}
		j := n.Int64()
		ids[i], ids[j] = ids[j], ids[i]
	}
	for pos, id := range ids {
		if _, err := q.Exec(ctx, `UPDATE submissions SET position = ? WHERE id = ?`, pos+1, id); err != nil {
			return err
		}
	}
	return nil
}
