package leagues

import (
	"context"
	"database/sql"
	"errors"
	"hash/fnv"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/music"
	"github.com/FizzyGalacticus/bside/internal/store"
)

const submissionCols = `id, round_id, user_id, provider, provider_id, url, embed_url, title, artist,
	artwork_url, duration_ms, note, created_at`

func scanSubmission(row rowScanner) (*Submission, error) {
	var s Submission
	err := row.Scan(&s.ID, &s.RoundID, &s.UserID, &s.Provider, &s.ProviderID, &s.URL, &s.EmbedURL, &s.Title,
		&s.Artist, &s.ArtworkURL, &s.DurationMS, &s.Note, &s.CreatedAt)
	if err != nil {
		return nil, store.NotFound(err)
	}
	return &s, nil
}

func listSubmissions(ctx context.Context, q store.Querier, roundID int64) ([]Submission, error) {
	rows, err := q.Query(ctx, `SELECT `+submissionCols+` FROM submissions WHERE round_id = ? ORDER BY id`, roundID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Submission{}
	for rows.Next() {
		s, err := scanSubmission(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

// PreviewLink resolves a link so the UI can show what will be submitted.
func (s *Service) PreviewLink(ctx context.Context, raw string) (*music.Track, error) {
	return s.resolver.Resolve(ctx, raw)
}

// SubmitInput is a song submission.
type SubmitInput struct {
	URL    string `json:"url"`
	Note   string `json:"note"`
	Title  string `json:"title"`  // optional override
	Artist string `json:"artist"` // optional override
}

// Submit enters a song into a round that is accepting submissions.
func (s *Service) Submit(ctx context.Context, actor Actor, roundID int64, in SubmitInput) (*Submission, error) {
	r, a, err := s.roundAccess(ctx, actor, roundID, false)
	if err != nil {
		return nil, err
	}
	if !a.member() {
		return nil, apperr.Forbidden("only league members can submit")
	}
	if r.Status != RoundSubmitting {
		return nil, apperr.Conflict("this round isn't accepting submissions")
	}
	in.Note = strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(in.Note) > 1000 {
		return nil, apperr.BadRequest("notes are limited to 1000 characters")
	}
	track, err := s.resolver.Resolve(ctx, in.URL)
	if err != nil {
		return nil, err
	}
	if t := strings.TrimSpace(in.Title); t != "" {
		track.Title = t
	}
	if ar := strings.TrimSpace(in.Artist); ar != "" {
		track.Artist = ar
	}
	var id int64
	err = s.db.InTx(ctx, func(tx store.Querier) error {
		var mine int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM submissions WHERE round_id = ? AND user_id = ?`,
			roundID, actor.ID).Scan(&mine); err != nil {
			return err
		}
		if mine >= a.league.SubmissionsPerUser {
			return apperr.Conflict("you've already used all %d of your submissions this round", a.league.SubmissionsPerUser)
		}
		id, err = tx.Insert(ctx, `INSERT INTO submissions (round_id, user_id, provider, provider_id, url, embed_url,
			title, artist, artwork_url, duration_ms, note, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			roundID, actor.ID, track.Provider, track.ProviderID, track.URL, track.EmbedURL, track.Title, track.Artist,
			track.ArtworkURL, track.DurationMS, in.Note, s.unix())
		if store.IsUniqueViolation(err) {
			return apperr.Conflict("someone already submitted that exact song this round; pick another!")
		}
		if err != nil {
			return err
		}
		// Submitting means they're playing after all.
		_, err = tx.Exec(ctx, `DELETE FROM round_skips WHERE round_id = ? AND user_id = ?`, roundID, actor.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := s.AdvanceLeague(ctx, r.LeagueID); err != nil {
		s.log.Error("advance after submit", "err", err)
	}
	return scanSubmission(s.db.QueryRow(ctx, `SELECT `+submissionCols+` FROM submissions WHERE id = ?`, id))
}

// DeleteSubmission withdraws a song. Players may withdraw their own while
// submissions are open; hosts and the superuser may remove any (moderation).
func (s *Service) DeleteSubmission(ctx context.Context, actor Actor, submissionID int64) error {
	sub, err := scanSubmission(s.db.QueryRow(ctx, `SELECT `+submissionCols+` FROM submissions WHERE id = ?`, submissionID))
	if errors.Is(err, store.ErrNotFound) {
		return apperr.NotFound("submission not found")
	}
	if err != nil {
		return err
	}
	r, a, err := s.roundAccess(ctx, actor, sub.RoundID, false)
	if err != nil {
		return err
	}
	own := sub.UserID == actor.ID && r.Status == RoundSubmitting
	if !own && !isHostRole(a.role) && !actor.Admin {
		return apperr.Forbidden("you can only withdraw your own song while submissions are open")
	}
	_, err = s.db.Exec(ctx, `DELETE FROM submissions WHERE id = ?`, submissionID)
	return err
}

// BallotEntry assigns points to one submission.
type BallotEntry struct {
	SubmissionID int64 `json:"submissionId"`
	Points       int   `json:"points"`
}

func requiredPoints(l *League, eligible int) int {
	return min(l.PointsPerVoter, l.MaxPointsPerSong*eligible)
}

// Vote replaces the actor's ballot for a round in its voting phase.
func (s *Service) Vote(ctx context.Context, actor Actor, roundID int64, ballot []BallotEntry) error {
	r, a, err := s.roundAccess(ctx, actor, roundID, false)
	if err != nil {
		return err
	}
	if !a.member() {
		return apperr.Forbidden("only league members can vote")
	}
	if r.Status != RoundVoting {
		return apperr.Conflict("this round isn't open for voting")
	}
	skipping, err := isSkipping(ctx, s.db, roundID, actor.ID)
	if err != nil {
		return err
	}
	if skipping {
		return apperr.Forbidden("you sat this round out, so you can't vote in it")
	}
	subs, err := listSubmissions(ctx, s.db, roundID)
	if err != nil {
		return err
	}
	owner := map[int64]int64{}
	eligible := 0
	for _, sub := range subs {
		owner[sub.ID] = sub.UserID
		if sub.UserID != actor.ID {
			eligible++
		}
	}
	total := 0
	seen := map[int64]bool{}
	for _, b := range ballot {
		uid, ok := owner[b.SubmissionID]
		switch {
		case !ok:
			return apperr.BadRequest("that song isn't in this round")
		case uid == actor.ID:
			return apperr.BadRequest("you can't vote for your own song")
		case seen[b.SubmissionID]:
			return apperr.BadRequest("each song can only appear once on your ballot")
		case b.Points < 0 || b.Points > a.league.MaxPointsPerSong:
			return apperr.BadRequest("each song can get at most %d points", a.league.MaxPointsPerSong)
		}
		seen[b.SubmissionID] = true
		total += b.Points
	}
	if need := requiredPoints(a.league, eligible); total != need {
		return apperr.BadRequest("you must hand out exactly %d points (you've used %d)", need, total)
	}
	now := s.unix()
	err = s.db.InTx(ctx, func(tx store.Querier) error {
		if _, err := tx.Exec(ctx, `DELETE FROM votes WHERE round_id = ? AND voter_id = ?`, roundID, actor.ID); err != nil {
			return err
		}
		for _, b := range ballot {
			if b.Points == 0 {
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO votes (round_id, voter_id, submission_id, points, created_at) VALUES (?, ?, ?, ?, ?)`,
				roundID, actor.ID, b.SubmissionID, b.Points, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := s.AdvanceLeague(ctx, r.LeagueID); err != nil {
		s.log.Error("advance after vote", "err", err)
	}
	return nil
}

// AddComment posts a comment on a submission during voting or after.
func (s *Service) AddComment(ctx context.Context, actor Actor, submissionID int64, body, visibility string) (*Comment, error) {
	var roundID int64
	err := s.db.QueryRow(ctx, `SELECT round_id FROM submissions WHERE id = ?`, submissionID).Scan(&roundID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("submission not found")
	}
	if err != nil {
		return nil, err
	}
	r, a, err := s.roundAccess(ctx, actor, roundID, false)
	if err != nil {
		return nil, err
	}
	if !a.member() && !actor.Admin {
		return nil, apperr.Forbidden("only league members can comment")
	}
	if r.Status != RoundVoting && r.Status != RoundFinished {
		return nil, apperr.Conflict("comments open once listening starts")
	}
	body = strings.TrimSpace(body)
	if body == "" || utf8.RuneCountInString(body) > 2000 {
		return nil, apperr.BadRequest("comments must be 1-2000 characters")
	}
	if visibility != VisibleAtResults {
		visibility = VisibleImmediately
	}
	id, err := s.db.Insert(ctx, `INSERT INTO comments (submission_id, user_id, body, visibility, created_at) VALUES (?, ?, ?, ?, ?)`,
		submissionID, actor.ID, body, visibility, s.unix())
	if err != nil {
		return nil, err
	}
	return &Comment{ID: id, SubmissionID: submissionID, UserID: actor.ID, Mine: true, Body: body, Visibility: visibility, CreatedAt: s.unix()}, nil
}

// DeleteComment removes a comment (author, league host or superuser).
func (s *Service) DeleteComment(ctx context.Context, actor Actor, commentID int64) error {
	var authorID, roundID int64
	err := s.db.QueryRow(ctx, `SELECT c.user_id, s.round_id FROM comments c JOIN submissions s ON s.id = c.submission_id WHERE c.id = ?`,
		commentID).Scan(&authorID, &roundID)
	if errors.Is(err, sql.ErrNoRows) {
		return apperr.NotFound("comment not found")
	}
	if err != nil {
		return err
	}
	if authorID != actor.ID {
		if _, _, err := s.roundAccess(ctx, actor, roundID, true); err != nil {
			return err
		}
	}
	_, err = s.db.Exec(ctx, `DELETE FROM comments WHERE id = ?`, commentID)
	return err
}

// VoteRef is one voter's points for an entry (shown with results).
type VoteRef struct {
	User   UserRef `json:"user"`
	Points int     `json:"points"`
}

// Entry is a submission as shown in a round's playlist.
type Entry struct {
	Submission
	Mine      bool      `json:"mine"`
	Submitter *UserRef  `json:"submitter"`
	Score     *SubScore `json:"score,omitempty"`
	VotesFrom []VoteRef `json:"votesFrom,omitempty"`
	Comments  []Comment `json:"comments"`
}

// Placement is a player's result in a round.
type Placement struct {
	User   UserRef `json:"user"`
	Points int     `json:"points"`
	Rank   int     `json:"rank"`
}

// RoundView is everything the round page needs, filtered for the viewer.
type RoundView struct {
	Round          Round         `json:"round"`
	League         League        `json:"league"`
	Rounds         []Round       `json:"rounds"`
	MyRole         string        `json:"myRole"`
	CanHost        bool          `json:"canHost"`
	MySubmissions  []Submission  `json:"mySubmissions"`
	Entries        []Entry       `json:"entries"`
	Submitted      []UserRef     `json:"submitted"`
	Voted          []UserRef     `json:"voted"`
	Members        int           `json:"members"`
	MyBallot       []BallotEntry `json:"myBallot"`
	RequiredPoints int           `json:"requiredPoints"`
	Placements     []Placement   `json:"placements,omitempty"`
	Skipping       bool          `json:"skipping"`
	Skipped        []UserRef     `json:"skipped"`
	Prompt         *HostPrompt   `json:"prompt,omitempty"`
}

// GetRound builds the round page for the actor, hiding identities and
// comments according to the league's anonymity rules.
func (s *Service) GetRound(ctx context.Context, actor Actor, roundID int64) (*RoundView, error) {
	r, err := getRound(ctx, s.db, roundID)
	if err != nil {
		return nil, err
	}
	a, err := s.viewable(ctx, actor, r.LeagueID)
	if err != nil {
		return nil, err
	}
	v := &RoundView{Round: *r, League: *a.league, MyRole: a.role, CanHost: isHostRole(a.role) || actor.Admin,
		MySubmissions: []Submission{}, Entries: []Entry{}, MyBallot: []BallotEntry{}}
	if v.Rounds, err = listRounds(ctx, s.db, r.LeagueID); err != nil {
		return nil, err
	}
	members, err := s.members(ctx, r.LeagueID)
	if err != nil {
		return nil, err
	}
	v.Members = len(members)
	if v.CanHost {
		if v.Prompt, err = s.hostPrompt(ctx, a.league, v.Rounds); err != nil {
			return nil, err
		}
	}
	skips, err := queryIDs(ctx, s.db, `SELECT user_id FROM round_skips WHERE round_id = ?`, roundID)
	if err != nil {
		return nil, err
	}
	v.Skipped = []UserRef{}
	for _, m := range members {
		if slices.Contains(skips, m.ID) {
			v.Skipped = append(v.Skipped, m.UserRef)
			v.Skipping = v.Skipping || m.ID == actor.ID
		}
	}
	canSeeActive := a.member() || actor.Admin
	if r.Status == RoundUpcoming || (!canSeeActive && r.Status != RoundFinished) {
		return v, nil
	}

	subs, err := listSubmissions(ctx, s.db, roundID)
	if err != nil {
		return nil, err
	}
	refs, err := s.userRefs(ctx, r.LeagueID, subs)
	if err != nil {
		return nil, err
	}
	submitted := map[int64]bool{}
	for _, sub := range subs {
		if sub.UserID == actor.ID {
			v.MySubmissions = append(v.MySubmissions, sub)
		}
		if !submitted[sub.UserID] {
			submitted[sub.UserID] = true
			v.Submitted = append(v.Submitted, refs[sub.UserID])
		}
	}
	if r.Status == RoundSubmitting {
		return v, nil
	}

	votes, err := loadVotes(ctx, s.db, roundID)
	if err != nil {
		return nil, err
	}
	voted := map[int64]bool{}
	eligible := 0
	for _, sub := range subs {
		if sub.UserID != actor.ID {
			eligible++
		}
	}
	v.RequiredPoints = requiredPoints(a.league, eligible)
	for _, vt := range votes {
		if !voted[vt.VoterID] {
			voted[vt.VoterID] = true
			ref, ok := refs[vt.VoterID]
			if !ok {
				if ref, err = s.userRef(ctx, vt.VoterID); err != nil {
					continue
				}
				refs[vt.VoterID] = ref
			}
			v.Voted = append(v.Voted, ref)
		}
		if vt.VoterID == actor.ID {
			v.MyBallot = append(v.MyBallot, BallotEntry{SubmissionID: vt.SubmissionID, Points: vt.Points})
		}
	}

	finished := r.Status == RoundFinished
	hidden := a.league.Anonymous && !finished
	comments, err := s.roundComments(ctx, roundID, actor.ID, finished, hidden, refs)
	if err != nil {
		return nil, err
	}

	var scores map[int64]SubScore
	if finished {
		subRefs := make([]subRef, len(subs))
		for i, sub := range subs {
			subRefs[i] = subRef{ID: sub.ID, UserID: sub.UserID}
		}
		subScores, userScores := scoreRound(subRefs, votes, a.league.PenalizeNoVote)
		scores = map[int64]SubScore{}
		for _, sc := range subScores {
			scores[sc.SubmissionID] = sc
		}
		for _, us := range userScores {
			v.Placements = append(v.Placements, Placement{User: refs[us.UserID], Points: us.Points, Rank: us.Rank})
		}
	}

	for _, sub := range subs {
		e := Entry{Submission: sub, Mine: sub.UserID == actor.ID, Comments: comments[sub.ID]}
		if e.Comments == nil {
			e.Comments = []Comment{}
		}
		if !hidden || e.Mine {
			ref := refs[sub.UserID]
			e.Submitter = &ref
		}
		if finished {
			sc := scores[sub.ID]
			e.Score = &sc
			for _, vt := range votes {
				if vt.SubmissionID == sub.ID {
					e.VotesFrom = append(e.VotesFrom, VoteRef{User: refs[vt.VoterID], Points: vt.Points})
				}
			}
			sort.Slice(e.VotesFrom, func(i, j int) bool { return e.VotesFrom[i].Points > e.VotesFrom[j].Points })
		}
		v.Entries = append(v.Entries, e)
	}
	if finished {
		sort.SliceStable(v.Entries, func(i, j int) bool { return v.Entries[i].Score.Rank < v.Entries[j].Score.Rank })
	} else {
		// A stable per-round shuffle so the order doesn't leak who submitted when.
		sort.Slice(v.Entries, func(i, j int) bool {
			return shuffleKey(roundID, v.Entries[i].ID) < shuffleKey(roundID, v.Entries[j].ID)
		})
	}
	return v, nil
}

func shuffleKey(roundID, subID int64) uint64 {
	h := fnv.New64a()
	var buf [16]byte
	for i := range 8 {
		buf[i] = byte(roundID >> (8 * i))
		buf[8+i] = byte(subID >> (8 * i))
	}
	_, _ = h.Write(buf[:])
	return h.Sum64()
}

// userRefs loads every user referenced by a round's members and submitters.
func (s *Service) userRefs(ctx context.Context, leagueID int64, subs []Submission) (map[int64]UserRef, error) {
	out := map[int64]UserRef{}
	members, err := s.members(ctx, leagueID)
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		out[m.ID] = m.UserRef
	}
	for _, sub := range subs {
		if _, ok := out[sub.UserID]; ok {
			continue
		}
		ref, err := s.userRef(ctx, sub.UserID)
		if err != nil {
			return nil, err
		}
		out[sub.UserID] = ref
	}
	return out, nil
}

func (s *Service) roundComments(ctx context.Context, roundID, viewerID int64, finished, hidden bool, refs map[int64]UserRef) (map[int64][]Comment, error) {
	rows, err := s.db.Query(ctx, `SELECT c.id, c.submission_id, c.user_id, c.body, c.visibility, c.created_at
		FROM comments c JOIN submissions s ON s.id = c.submission_id WHERE s.round_id = ? ORDER BY c.created_at, c.id`, roundID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]Comment{}
	for rows.Next() {
		var c Comment
		if err := rows.Scan(&c.ID, &c.SubmissionID, &c.UserID, &c.Body, &c.Visibility, &c.CreatedAt); err != nil {
			return nil, err
		}
		c.Mine = c.UserID == viewerID
		if !finished && c.Visibility == VisibleAtResults && !c.Mine {
			continue
		}
		if !hidden || c.Mine {
			ref, ok := refs[c.UserID]
			if !ok {
				ref = UserRef{ID: c.UserID, Username: "former-member", DisplayName: "Former member"}
			}
			c.Author = &ref
		}
		out[c.SubmissionID] = append(out[c.SubmissionID], c)
	}
	return out, rows.Err()
}
