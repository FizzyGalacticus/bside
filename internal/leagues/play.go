package leagues

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/music"
	"github.com/FizzyGalacticus/bside/internal/notify"
	"github.com/FizzyGalacticus/bside/internal/store"
)

const submissionCols = `id, ref, round_id, user_id, provider, provider_id, url, embed_url, title, artist,
	artwork_url, duration_ms, note, position, created_at`

func scanSubmission(row rowScanner) (*Submission, error) {
	var s Submission
	err := row.Scan(&s.ID, &s.Ref, &s.RoundID, &s.UserID, &s.Provider, &s.ProviderID, &s.URL, &s.EmbedURL, &s.Title,
		&s.Artist, &s.ArtworkURL, &s.DurationMS, &s.Note, &s.Position, &s.CreatedAt)
	if err != nil {
		return nil, store.NotFound(err)
	}
	return &s, nil
}

// submissionByRef finds a submission by its public id.
func submissionByRef(ctx context.Context, q store.Querier, ref string) (*Submission, error) {
	sub, err := scanSubmission(q.QueryRow(ctx, `SELECT `+submissionCols+` FROM submissions WHERE ref = ?`, ref))
	if errors.Is(err, store.ErrNotFound) {
		return nil, apperr.NotFound("song not found")
	}
	return sub, err
}

// listSubmissions returns a round's songs in playlist order: the order
// shuffled when voting opened, falling back to the random ref.
func listSubmissions(ctx context.Context, q store.Querier, roundID int64) ([]Submission, error) {
	rows, err := q.Query(ctx, `SELECT `+submissionCols+` FROM submissions WHERE round_id = ? ORDER BY position, ref`, roundID)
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
		var err error
		id, err = s.insertSubmission(ctx, tx, a.league, roundID, actor.ID, track, in.Note)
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

// insertSubmission adds a song to a round, enforcing the per-player limit
// and the no-duplicates rule, and cancels any skip by that player.
func (s *Service) insertSubmission(ctx context.Context, tx store.Querier, l *League, roundID, userID int64, track *music.Track, note string) (int64, error) {
	var mine int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM submissions WHERE round_id = ? AND user_id = ?`,
		roundID, userID).Scan(&mine); err != nil {
		return 0, err
	}
	if mine >= l.SubmissionsPerUser {
		return 0, apperr.Conflict("you've already used all %d of your submissions this round", l.SubmissionsPerUser)
	}
	id, err := tx.Insert(ctx, `INSERT INTO submissions (ref, round_id, user_id, provider, provider_id, url, embed_url,
		title, artist, artwork_url, duration_ms, note, position, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		store.RandomRef(), roundID, userID, track.Provider, track.ProviderID, track.URL, track.EmbedURL, track.Title,
		track.Artist, track.ArtworkURL, track.DurationMS, note, 0, s.unix())
	if store.IsUniqueViolation(err) {
		return 0, apperr.Conflict("someone already submitted that exact song this round; pick another!")
	}
	if err != nil {
		return 0, err
	}
	// Submitting means they're playing after all.
	_, err = tx.Exec(ctx, `DELETE FROM round_skips WHERE round_id = ? AND user_id = ?`, roundID, userID)
	return id, err
}

// DeleteSubmission withdraws a song. Players may withdraw their own while
// submissions are open; hosts and the superuser may remove any (moderation).
func (s *Service) DeleteSubmission(ctx context.Context, actor Actor, ref string) error {
	sub, err := submissionByRef(ctx, s.db, ref)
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
	_, err = s.db.Exec(ctx, `DELETE FROM submissions WHERE id = ?`, sub.ID)
	return err
}

// BallotEntry assigns points to one submission (by its public id).
type BallotEntry struct {
	SubmissionID string `json:"submissionId"`
	Points       int    `json:"points"`
}

// voteBlock explains why a member may not vote in a round, or returns ""
// if they may. Only players who submitted every song they were allowed to
// can vote.
func voteBlock(l *League, skipping bool, count int) string {
	switch {
	case skipping:
		return "You sat this round out, so you can listen and comment but not vote."
	case count == 0:
		return "Only players who submitted a song this round can vote. You can still listen and comment."
	case count < l.SubmissionsPerUser:
		return fmt.Sprintf("Only players who submitted all %d songs this round can vote. You can still listen and comment.", l.SubmissionsPerUser)
	}
	return ""
}

func requiredPoints(l *League, eligible int) int {
	return min(l.PointsPerVoter, l.MaxPointsPerSong*eligible)
}

// checkBallot validates a ballot from actor for a round in its voting phase
// and converts it to internal votes. Only players who submitted every song
// they were allowed to may vote. A complete ballot must hand out exactly the
// required points; a draft may hand out fewer.
func (s *Service) checkBallot(ctx context.Context, actor Actor, roundID int64, ballot []BallotEntry, complete bool) (*Round, []ballotVote, error) {
	r, a, err := s.roundAccess(ctx, actor, roundID, false)
	if err != nil {
		return nil, nil, err
	}
	if !a.member() {
		return nil, nil, apperr.Forbidden("only league members can vote")
	}
	if r.Status != RoundVoting {
		return nil, nil, apperr.Conflict("this round isn't open for voting")
	}
	skipping, err := isSkipping(ctx, s.db, roundID, actor.ID)
	if err != nil {
		return nil, nil, err
	}
	subs, err := listSubmissions(ctx, s.db, roundID)
	if err != nil {
		return nil, nil, err
	}
	byRef := map[string]Submission{}
	mine, eligible := 0, 0
	for _, sub := range subs {
		byRef[sub.Ref] = sub
		if sub.UserID == actor.ID {
			mine++
		} else {
			eligible++
		}
	}
	if reason := voteBlock(a.league, skipping, mine); reason != "" {
		return nil, nil, apperr.Forbidden("%s", reason)
	}
	total := 0
	seen := map[string]bool{}
	var votes []ballotVote
	for _, b := range ballot {
		sub, ok := byRef[b.SubmissionID]
		switch {
		case !ok:
			return nil, nil, apperr.BadRequest("that song isn't in this round")
		case sub.UserID == actor.ID:
			return nil, nil, apperr.BadRequest("you can't vote for your own song")
		case seen[b.SubmissionID]:
			return nil, nil, apperr.BadRequest("each song can only appear once on your ballot")
		case b.Points < 0 || b.Points > a.league.MaxPointsPerSong:
			return nil, nil, apperr.BadRequest("each song can get at most %d points", a.league.MaxPointsPerSong)
		}
		seen[b.SubmissionID] = true
		total += b.Points
		if b.Points > 0 {
			votes = append(votes, ballotVote{VoterID: actor.ID, SubmissionID: sub.ID, Points: b.Points})
		}
	}
	need := requiredPoints(a.league, eligible)
	if complete && total != need {
		return nil, nil, apperr.BadRequest("you must hand out exactly %d points (you've used %d)", need, total)
	}
	if total > need {
		return nil, nil, apperr.BadRequest("you only have %d points to hand out", need)
	}
	return r, votes, nil
}

func replaceVotes(ctx context.Context, tx store.Querier, table string, roundID, voterID int64, votes []ballotVote, now int64) error {
	if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE round_id = ? AND voter_id = ?`, roundID, voterID); err != nil {
		return err
	}
	col := "created_at"
	if table == "vote_drafts" {
		col = "updated_at"
	}
	for _, v := range votes {
		if _, err := tx.Exec(ctx, `INSERT INTO `+table+` (round_id, voter_id, submission_id, points, `+col+`) VALUES (?, ?, ?, ?, ?)`,
			roundID, voterID, v.SubmissionID, v.Points, now); err != nil {
			return err
		}
	}
	return nil
}

// Vote replaces the actor's submitted ballot and clears their draft.
func (s *Service) Vote(ctx context.Context, actor Actor, roundID int64, ballot []BallotEntry) error {
	r, votes, err := s.checkBallot(ctx, actor, roundID, ballot, true)
	if err != nil {
		return err
	}
	err = s.db.InTx(ctx, func(tx store.Querier) error {
		if err := replaceVotes(ctx, tx, "votes", roundID, actor.ID, votes, s.unix()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM vote_drafts WHERE round_id = ? AND voter_id = ?`, roundID, actor.ID)
		return err
	})
	if err != nil {
		return err
	}
	if err := s.AdvanceLeague(ctx, r.LeagueID); err != nil {
		s.log.Error("advance after vote", "err", err)
	}
	return nil
}

// SaveBallotDraft auto-saves the actor's in-progress ballot. If they never
// submit a ballot, the draft is published as-is when voting closes.
func (s *Service) SaveBallotDraft(ctx context.Context, actor Actor, roundID int64, ballot []BallotEntry) error {
	_, votes, err := s.checkBallot(ctx, actor, roundID, ballot, false)
	if err != nil {
		return err
	}
	return s.db.InTx(ctx, func(tx store.Querier) error {
		return replaceVotes(ctx, tx, "vote_drafts", roundID, actor.ID, votes, s.unix())
	})
}

// publishVoteDrafts turns the drafts of voters who never submitted a ballot
// into their votes, as voting closes, and discards all of the round's
// drafts. Drafts count however many points they hand out.
func (s *Service) publishVoteDrafts(ctx context.Context, tx store.Querier, l *League, r *Round, p *progress) ([]event, error) {
	drafts, err := countsByUser(ctx, tx, `SELECT voter_id, SUM(points) FROM vote_drafts WHERE round_id = ? GROUP BY voter_id`, r.ID)
	if err != nil {
		return nil, err
	}
	var published []int64
	for uid, points := range drafts {
		if p.voted[uid] > 0 || points <= 0 || !slices.Contains(p.voters, uid) {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO votes (round_id, voter_id, submission_id, points, created_at)
			SELECT round_id, voter_id, submission_id, points, ? FROM vote_drafts WHERE round_id = ? AND voter_id = ?`,
			s.unix(), r.ID, uid); err != nil {
			return nil, err
		}
		p.voted[uid] = 1
		published = append(published, uid)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM vote_drafts WHERE round_id = ?`, r.ID); err != nil {
		return nil, err
	}
	if len(published) == 0 {
		return nil, nil
	}
	return []event{{published, notify.Message{
		Title: fmt.Sprintf("%s · %s: your draft votes were counted", l.Name, r.Title),
		Body:  "You didn't submit your ballot before voting closed, so your saved draft was submitted as-is.",
		Link:  roundLink(r.ID),
	}}}, nil
}

// AddComment posts a comment on a submission during voting or after.
func (s *Service) AddComment(ctx context.Context, actor Actor, ref, body, visibility string) (*Comment, error) {
	sub, err := submissionByRef(ctx, s.db, ref)
	if err != nil {
		return nil, err
	}
	submissionID := sub.ID
	r, a, err := s.roundAccess(ctx, actor, sub.RoundID, false)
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
	// Votes is how many players have given this song points so far; shown
	// during voting. Who voted for what waits for the results.
	Votes     *int      `json:"votes,omitempty"`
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
	Round         Round        `json:"round"`
	League        League       `json:"league"`
	Rounds        []Round      `json:"rounds"`
	MyRole        string       `json:"myRole"`
	CanHost       bool         `json:"canHost"`
	MySubmissions []Submission `json:"mySubmissions"`
	Entries       []Entry      `json:"entries"`
	Submitted     []UserRef    `json:"submitted"`
	// While submissions are open: players who still owe songs, and those
	// whose auto-submit drafts will go in at the deadline.
	Waiting        []UserRef     `json:"waiting"`
	AutoReady      []UserRef     `json:"autoReady"`
	Voted          []UserRef     `json:"voted"`
	Members        int           `json:"members"`
	MyBallot       []BallotEntry `json:"myBallot"`
	RequiredPoints int           `json:"requiredPoints"`
	CanVote        bool          `json:"canVote"`
	VoteBlocked    string        `json:"voteBlocked,omitempty"` // why the viewer can't vote
	Voters         int           `json:"voters"`                // players allowed to vote
	Placements     []Placement   `json:"placements,omitempty"`
	Skipping       bool          `json:"skipping"`
	Skipped        []UserRef     `json:"skipped"`
	Prompt         *HostPrompt   `json:"prompt,omitempty"`
	MyDrafts       []Draft       `json:"myDrafts"`
	Visitor        bool          `json:"visitor"`
	// MyBallotDraft holds unsubmitted ballot changes, if any.
	MyBallotDraft []BallotEntry `json:"myBallotDraft"`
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
	v.MyDrafts = []Draft{}
	if a.member() && (r.Status == RoundUpcoming || r.Status == RoundSubmitting) {
		if v.MyDrafts, err = listDrafts(ctx, s.db, roundID, actor.ID); err != nil {
			return nil, err
		}
	}
	canSeeActive := a.member() || actor.Admin
	visitor := a.visitor(actor)
	v.Visitor = visitor
	if r.Status == RoundUpcoming || (!canSeeActive && r.Status != RoundFinished) || (visitor && !a.league.PublicResults) {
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
	counts := map[int64]int{}
	refByID := map[int64]string{}
	for _, sub := range subs {
		refByID[sub.ID] = sub.Ref
		if sub.UserID == actor.ID {
			v.MySubmissions = append(v.MySubmissions, sub)
		}
		if counts[sub.UserID] == 0 {
			v.Submitted = append(v.Submitted, refs[sub.UserID])
		}
		counts[sub.UserID]++
	}
	sortByName(v.Submitted)
	if r.Status == RoundSubmitting {
		return v, s.submissionProgress(ctx, a.league, r, v, refs, counts)
	}

	votes, err := loadVotes(ctx, s.db, roundID)
	if err != nil {
		return nil, err
	}
	for _, n := range counts {
		if n >= a.league.SubmissionsPerUser {
			v.Voters++
		}
	}
	if a.member() {
		v.VoteBlocked = voteBlock(a.league, v.Skipping, counts[actor.ID])
		v.CanVote = v.VoteBlocked == "" && r.Status == RoundVoting
	}
	v.RequiredPoints = requiredPoints(a.league, len(subs)-counts[actor.ID])
	voted := map[int64]bool{}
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
			v.MyBallot = append(v.MyBallot, BallotEntry{SubmissionID: refByID[vt.SubmissionID], Points: vt.Points})
		}
	}
	sortByName(v.Voted)
	v.MyBallotDraft = []BallotEntry{}
	if v.CanVote {
		rows, err := s.db.Query(ctx, `SELECT submission_id, points FROM vote_drafts WHERE round_id = ? AND voter_id = ?`, roundID, actor.ID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var sid int64
			var pts int
			if err := rows.Scan(&sid, &pts); err != nil {
				rows.Close()
				return nil, err
			}
			v.MyBallotDraft = append(v.MyBallotDraft, BallotEntry{SubmissionID: refByID[sid], Points: pts})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	finished := r.Status == RoundFinished
	hidden := a.league.Anonymous && !finished
	comments, err := s.roundComments(ctx, roundID, actor.ID, finished, hidden, refs)
	if err != nil {
		return nil, err
	}
	if visitor && !a.league.PublicComments {
		comments = nil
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

	// subs are already in the shuffled playlist order.
	for _, sub := range subs {
		e := Entry{Submission: sub, Mine: sub.UserID == actor.ID, Comments: comments[sub.ID]}
		if e.Comments == nil {
			e.Comments = []Comment{}
		}
		if !hidden || e.Mine {
			ref := refs[sub.UserID]
			e.Submitter = &ref
		}
		if r.Status == RoundVoting {
			n := 0
			for _, vt := range votes {
				if vt.SubmissionID == sub.ID {
					n++
				}
			}
			e.Votes = &n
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
	}
	return v, nil
}

// sortByName orders people alphabetically so lists never reveal who did
// something first.
func sortByName(users []UserRef) {
	sort.Slice(users, func(i, j int) bool {
		return strings.ToLower(users[i].DisplayName) < strings.ToLower(users[j].DisplayName)
	})
}

// userRefs loads every user referenced by a round's members and submitters.
// submissionProgress fills in who has submitted every song, who is still
// waiting to, and who has auto-submit drafts lined up. Songs themselves stay
// hidden until voting opens.
func (s *Service) submissionProgress(ctx context.Context, l *League, r *Round, v *RoundView, refs map[int64]UserRef, counts map[int64]int) error {
	members, err := memberIDs(ctx, s.db, l.ID)
	if err != nil {
		return err
	}
	p, err := loadProgress(ctx, s.db, l, r, members)
	if err != nil {
		return err
	}
	auto := map[int64]bool{}
	for _, uid := range p.autoReady {
		auto[uid] = true
	}
	v.Submitted, v.Waiting, v.AutoReady = []UserRef{}, []UserRef{}, []UserRef{}
	for _, uid := range p.active {
		switch {
		case counts[uid] >= l.SubmissionsPerUser:
			v.Submitted = append(v.Submitted, refs[uid])
		case auto[uid]:
			v.AutoReady = append(v.AutoReady, refs[uid])
		default:
			v.Waiting = append(v.Waiting, refs[uid])
		}
	}
	sortByName(v.Submitted)
	sortByName(v.Waiting)
	sortByName(v.AutoReady)
	return nil
}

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
