package leagues

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FizzyGalacticus/bside/internal/accounts"
	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/music"
	"github.com/FizzyGalacticus/bside/internal/notify"
	"github.com/FizzyGalacticus/bside/internal/store"
)

func TestScoreRoundPenaltyAndRanks(t *testing.T) {
	subs := []subRef{{1, 10}, {2, 20}, {3, 30}, {4, 40}}
	votes := []ballotVote{
		{10, 2, 5}, {10, 3, 5}, // user 10 votes
		{20, 1, 4}, {20, 3, 6}, // user 20 votes
		{30, 2, 10}, // user 30 votes
		// user 40 doesn't vote
		{99, 4, 10}, // a non-submitting member votes for 40
	}
	scores, users := scoreRound(subs, votes, true)
	byID := map[int64]SubScore{}
	for _, s := range scores {
		byID[s.SubmissionID] = s
	}
	if got := byID[4]; !got.Penalized || got.Points != 0 || got.RawPoints != 10 {
		t.Fatalf("expected sub 4 penalized to 0 (raw 10), got %+v", got)
	}
	if byID[2].Points != 15 || byID[2].Rank != 1 {
		t.Fatalf("sub 2 should win with 15, got %+v", byID[2])
	}
	if byID[3].Points != 11 || byID[3].Rank != 2 {
		t.Fatalf("sub 3 should be 2nd with 11, got %+v", byID[3])
	}
	if users[0].UserID != 20 || users[0].Rank != 1 {
		t.Fatalf("user 20 should lead, got %+v", users)
	}

	_, users = scoreRound(subs, votes, false)
	for _, u := range users {
		if u.UserID == 40 && u.Points != 10 {
			t.Fatalf("without penalty user 40 keeps 10 points, got %d", u.Points)
		}
	}
}

func TestScoreRoundTiesShareRank(t *testing.T) {
	subs := []subRef{{1, 10}, {2, 20}, {3, 30}}
	votes := []ballotVote{{10, 2, 3}, {20, 1, 3}, {30, 1, 1}, {30, 2, 1}}
	scores, _ := scoreRound(subs, votes, false)
	if scores[0].Rank != 1 || scores[1].Rank != 1 || scores[2].Rank != 3 {
		t.Fatalf("expected ranks 1,1,3 got %d,%d,%d", scores[0].Rank, scores[1].Rank, scores[2].Rank)
	}
}

func TestPlanSchedule(t *testing.T) {
	start := int64(1000)
	rounds := []Round{
		{Status: RoundFinished, VotesDueAt: new(int64(5000))},
		{Status: RoundUpcoming, SubmissionSecs: 100, VotingSecs: 50},
		{Status: RoundUpcoming, SubmissionSecs: 10, VotingSecs: 10},
	}
	planSchedule(rounds, &start, 7, 0)
	if *rounds[1].OpensAt != 5007 || *rounds[1].SubmissionsDueAt != 5107 || *rounds[1].VotesDueAt != 5157 {
		t.Fatalf("round 2 schedule wrong: %d %d %d", *rounds[1].OpensAt, *rounds[1].SubmissionsDueAt, *rounds[1].VotesDueAt)
	}
	if *rounds[2].OpensAt != 5164 {
		t.Fatalf("round 3 should open after round 2 plus gap, got %d", *rounds[2].OpensAt)
	}
	planSchedule(rounds, nil, 0, 0)
	if rounds[1].OpensAt != nil {
		t.Fatal("draft leagues have no schedule")
	}
}

func TestApplyPush(t *testing.T) {
	r := &Round{Status: RoundSubmitting, SubmissionsDueAt: new(int64(100)), VotesDueAt: new(int64(200))}
	if err := applyPush(r, RoundSubmitting, 50, 0); err != nil {
		t.Fatal(err)
	}
	if *r.SubmissionsDueAt != 150 || *r.VotesDueAt != 250 {
		t.Fatalf("pushing submissions should shift both deadlines: %d %d", *r.SubmissionsDueAt, *r.VotesDueAt)
	}
	if err := applyPush(r, RoundVoting, -500, 0); err == nil {
		t.Fatal("expected error pulling the deadline into the past")
	}
	v := &Round{Status: RoundVoting, SubmissionsDueAt: new(int64(100)), VotesDueAt: new(int64(200))}
	if err := applyPush(v, RoundSubmitting, 50, 0); err == nil {
		t.Fatal("expected error pushing submissions during voting")
	}
}

// --- integration ---

type fakeResolver struct{}

func (fakeResolver) Resolve(_ context.Context, raw string) (*music.Track, error) {
	if raw == "not-a-song" {
		return nil, apperr.BadRequest("unsupported link")
	}
	return &music.Track{Provider: "youtube", ProviderID: raw, URL: "https://youtu.be/" + raw, Title: "Song " + raw}, nil
}

type recorder struct {
	mu   sync.Mutex
	msgs map[int64][]string
}

func (r *recorder) Notify(_ context.Context, ids []int64, m notify.Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range ids {
		r.msgs[id] = append(r.msgs[id], m.Title)
	}
	return nil
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }

// must panics on error, which fails the running test with a stack trace.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func newTestDB(t *testing.T) *store.DB {
	t.Helper()
	ctx := context.Background()
	dialect, dsn := store.SQLite, filepath.Join(t.TempDir(), "test.db")
	if d := os.Getenv("BSIDE_TEST_DB_DRIVER"); d != "" {
		dialect, dsn = must(store.ParseDialect(d)), os.Getenv("BSIDE_TEST_DB_DSN")
	}
	db := must(store.Open(ctx, dialect, dsn))
	t.Cleanup(func() { _ = db.Close() })
	resetDB(t, db)
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return db
}

// resetDB drops all tables so external databases start clean.
func resetDB(t *testing.T, db *store.DB) {
	if db.Dialect() == store.SQLite {
		return
	}
	ctx := context.Background()
	tables := []string{"vote_drafts", "submission_drafts", "round_skips", "user_identities", "push_subscriptions", "notifications", "comments", "votes", "submissions", "rounds", "invites",
		"join_requests", "league_members", "leagues", "settings", "sessions", "users", "schema_migrations"}
	for _, tbl := range tables {
		stmt := "DROP TABLE IF EXISTS " + tbl
		if db.Dialect() == store.Postgres {
			stmt += " CASCADE"
		}
		if _, err := db.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLeagueLifecycle(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	accts := accounts.NewService(db)
	rec := &recorder{msgs: map[int64][]string{}}
	svc := NewService(db, fakeResolver{}, rec, slog.New(slog.NewTextHandler(io.Discard, nil)))
	clk := &clock{t: time.Unix(1_700_000_000, 0)}
	svc.now = clk.now

	var users []*accounts.User
	for i := range 4 {
		users = append(users, must(accts.Create(ctx, fmt.Sprintf("player%d", i), "", "password123", false)))
	}
	host := Actor{ID: users[0].ID}
	actors := []Actor{host, {ID: users[1].ID}, {ID: users[2].ID}, {ID: users[3].ID}}

	l := must(svc.Create(ctx, host, LeagueInput{
		Name: new("Test League"), IsPublic: new(true), NumRounds: 2,
		PointsPerVoter: new(6), MaxPointsPerSong: new(4),
		SubmissionSecs: new(int64(3600 * 24)), VotingSecs: new(int64(3600 * 24)),
	}))

	// Membership: one invite, one join request, one approval.
	must(svc.Invite(ctx, host, l.ID, users[1].ID))
	invites := must(svc.MyInvites(ctx, actors[1]))
	must(svc.AcceptInvite(ctx, actors[1], invites[0].ID))
	must(svc.RequestJoin(ctx, actors[2], l.ID, "let me in"))
	detail := must(svc.Get(ctx, host, l.ID))
	if len(detail.Requests) != 1 {
		t.Fatalf("expected 1 join request, got %d", len(detail.Requests))
	}
	if err := svc.ResolveJoinRequest(ctx, host, detail.Requests[0].ID, true); err != nil {
		t.Fatal(err)
	}
	must(svc.Invite(ctx, host, l.ID, users[3].ID))
	invites = must(svc.MyInvites(ctx, actors[3]))
	must(svc.AcceptInvite(ctx, actors[3], invites[0].ID))

	// Reorder rounds before starting.
	rounds := must(listRounds(ctx, db, l.ID))
	rounds = must(svc.Reorder(ctx, host, l.ID, []int64{rounds[1].ID, rounds[0].ID}))
	if rounds[0].Title != "Round 2" {
		t.Fatalf("reorder failed: %+v", rounds)
	}

	must(svc.Start(ctx, host, l.ID, nil))
	rounds = must(listRounds(ctx, db, l.ID))
	r1 := rounds[0]
	if r1.Status != RoundSubmitting {
		t.Fatalf("first round should be open, got %s", r1.Status)
	}
	if rounds[1].OpensAt == nil || *rounds[1].OpensAt != *r1.VotesDueAt {
		t.Fatal("second round should be scheduled right after the first")
	}

	// Push the submission deadline by a day; round 2 should shift too.
	before := *rounds[1].OpensAt
	must(svc.Push(ctx, host, r1.ID, RoundSubmitting, 86400))
	rounds = must(listRounds(ctx, db, l.ID))
	if *rounds[1].OpensAt != before+86400 {
		t.Fatalf("pushing should cascade: %d vs %d", *rounds[1].OpensAt, before+86400)
	}

	// Everyone submits; early advance moves to voting.
	subIDs := map[int64]string{}
	for i, a := range actors {
		sub := must(svc.Submit(ctx, a, r1.ID, SubmitInput{URL: fmt.Sprintf("song%d", i)}))
		subIDs[a.ID] = sub.Ref
	}
	if _, err := svc.Submit(ctx, actors[0], r1.ID, SubmitInput{URL: "extra"}); err == nil {
		t.Fatal("expected submission limit / phase error")
	}
	// Voting doesn't start on its own: the host gets a button to confirm it.
	view := must(svc.GetRound(ctx, actors[1], r1.ID))
	if view.Round.Status != RoundSubmitting {
		t.Fatalf("voting must wait for the host or the deadline, got %s", view.Round.Status)
	}
	if len(view.Entries) != 0 || len(view.Waiting) != 0 || len(view.Submitted) != len(actors) {
		t.Fatalf("songs stay hidden until voting; everyone should show as submitted: %+v", view)
	}
	if p := must(svc.GetRound(ctx, host, r1.ID)).Prompt; p == nil || p.Kind != "startVoting" {
		t.Fatalf("host should be prompted to start voting, got %+v", p)
	}
	must(svc.Advance(ctx, host, r1.ID))
	view = must(svc.GetRound(ctx, actors[1], r1.ID))
	if view.Round.Status != RoundVoting {
		t.Fatalf("round should be voting after the host starts it, got %s", view.Round.Status)
	}
	for _, e := range view.Entries {
		if !e.Mine && e.Submitter != nil {
			t.Fatal("submitters must be anonymous during voting")
		}
	}

	// Ballot validation.
	if err := svc.Vote(ctx, actors[0], r1.ID, []BallotEntry{{subIDs[actors[0].ID], 4}, {subIDs[actors[1].ID], 2}}); err == nil {
		t.Fatal("voting for yourself must fail")
	}
	if err := svc.Vote(ctx, actors[0], r1.ID, []BallotEntry{{subIDs[actors[1].ID], 5}, {subIDs[actors[2].ID], 1}}); err == nil {
		t.Fatal("exceeding per-song cap must fail")
	}
	// Players 0-2 vote; player 3 doesn't.
	ballots := map[int][]BallotEntry{
		0: {{subIDs[actors[1].ID], 4}, {subIDs[actors[2].ID], 2}},
		1: {{subIDs[actors[0].ID], 4}, {subIDs[actors[3].ID], 2}},
		2: {{subIDs[actors[1].ID], 4}, {subIDs[actors[3].ID], 2}},
	}
	for i, b := range ballots {
		if err := svc.Vote(ctx, actors[i], r1.ID, b); err != nil {
			t.Fatal(err)
		}
	}
	// Comment hidden until results.
	must(svc.AddComment(ctx, actors[0], subIDs[actors[1].ID], "banger", VisibleAtResults))
	must(svc.AddComment(ctx, actors[2], subIDs[actors[1].ID], "nice", VisibleImmediately))
	view = must(svc.GetRound(ctx, actors[1], r1.ID))
	for _, e := range view.Entries {
		if e.Ref == subIDs[actors[1].ID] {
			if len(e.Comments) != 1 || e.Comments[0].Author != nil {
				t.Fatalf("expected one anonymous immediate comment, got %+v", e.Comments)
			}
		}
	}

	// Player 3 never votes, so the deadline has to pass.
	clk.add(3 * 24 * time.Hour)
	if err := svc.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	view = must(svc.GetRound(ctx, actors[1], r1.ID))
	if view.Round.Status != RoundFinished {
		t.Fatalf("round should be finished, got %s", view.Round.Status)
	}
	if view.Entries[0].Submitter.ID != actors[1].ID || view.Entries[0].Score.Points != 8 {
		t.Fatalf("player1 should win with 8, got %+v", view.Entries[0])
	}
	for _, e := range view.Entries {
		if e.Submitter.ID == actors[3].ID && (!e.Score.Penalized || e.Score.Points != 0) {
			t.Fatalf("non-voter should be penalized: %+v", e.Score)
		}
		if e.Ref == subIDs[actors[1].ID] && (len(e.Comments) != 2 || e.Comments[0].Author == nil) {
			t.Fatalf("all comments with authors should show at results: %+v", e.Comments)
		}
	}

	// Round 2 opened automatically; nobody submits, so it's skipped and the league ends.
	rounds = must(listRounds(ctx, db, l.ID))
	if rounds[1].Status != RoundSubmitting {
		t.Fatalf("round 2 should be open, got %s", rounds[1].Status)
	}
	clk.add(30 * 24 * time.Hour)
	if err := svc.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	got := must(getLeague(ctx, db, l.ID))
	if got.Status != LeagueFinished {
		t.Fatalf("league should be finished, got %s", got.Status)
	}

	stats := must(svc.UserStats(ctx, actors[0], actors[1].ID))
	if stats.RoundPodiums.First != 1 || stats.LeaguePodiums.First != 1 || stats.TotalPoints != 8 || stats.VotesReceived != 2 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if len(stats.TopFans) != 2 {
		t.Fatalf("expected 2 fans, got %+v", stats.TopFans)
	}
	if n := len(rec.msgs[actors[1].ID]); n < 4 {
		t.Fatalf("expected several notifications for player1, got %v", rec.msgs[actors[1].ID])
	}
}

func TestSkipAndHostPrompts(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	accts := accounts.NewService(db)
	rec := &recorder{msgs: map[int64][]string{}}
	svc := NewService(db, fakeResolver{}, rec, slog.New(slog.NewTextHandler(io.Discard, nil)))
	clk := &clock{t: time.Unix(1_700_000_000, 0)}
	svc.now = clk.now

	var actors []Actor
	for i := range 3 {
		u := must(accts.Create(ctx, fmt.Sprintf("skipper%d", i), "", "password123", false))
		actors = append(actors, Actor{ID: u.ID})
	}
	host := actors[0]
	l := must(svc.Create(ctx, host, LeagueInput{
		Name: new("No rush"), NumRounds: 2, EarlyAdvance: new(false), GapSecs: new(int64(86400)),
		SubmissionSecs: new(int64(3 * 86400)), VotingSecs: new(int64(3 * 86400)),
	}))
	for _, a := range actors[1:] {
		must(svc.Invite(ctx, host, l.ID, a.ID))
		inv := must(svc.MyInvites(ctx, a))
		must(svc.AcceptInvite(ctx, a, inv[0].ID))
	}
	must(svc.Start(ctx, host, l.ID, nil))
	rounds := must(listRounds(ctx, db, l.ID))
	r1, r2 := rounds[0], rounds[1]

	// Player 2 pre-skips round 2 and sits out round 1.
	if err := svc.SetSkip(ctx, actors[2], r2.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetSkip(ctx, actors[2], r1.ID, true); err != nil {
		t.Fatal(err)
	}
	sums := must(svc.MyLeagues(ctx, actors[2]))
	if sums[0].NeedsAction != "" {
		t.Fatalf("a skipping player shouldn't be asked to submit, got %q", sums[0].NeedsAction)
	}
	must(svc.Submit(ctx, actors[0], r1.ID, SubmitInput{URL: "a"}))
	must(svc.Submit(ctx, actors[1], r1.ID, SubmitInput{URL: "b"}))

	// With early advance off, the round waits and the hosts get a prompt.
	view := must(svc.GetRound(ctx, host, r1.ID))
	if view.Round.Status != RoundSubmitting {
		t.Fatalf("round should wait for the host, got %s", view.Round.Status)
	}
	if view.Prompt == nil || view.Prompt.Kind != "startVoting" {
		t.Fatalf("expected a startVoting prompt, got %+v", view.Prompt)
	}
	if len(view.Skipped) != 1 || view.Skipped[0].ID != actors[2].ID {
		t.Fatalf("expected player 2 listed as skipping, got %+v", view.Skipped)
	}
	if !slices.ContainsFunc(rec.msgs[host.ID], func(m string) bool { return strings.Contains(m, "everyone has submitted") }) {
		t.Fatalf("host should be told everyone is in: %v", rec.msgs[host.ID])
	}
	must(svc.Advance(ctx, host, r1.ID))

	other := func(a Actor) string {
		for _, e := range must(svc.GetRound(ctx, a, r1.ID)).Entries {
			if !e.Mine {
				return e.Ref
			}
		}
		return ""
	}
	for _, a := range actors[:2] {
		if err := svc.Vote(ctx, a, r1.ID, []BallotEntry{{SubmissionID: other(a), Points: 5}}); err != nil {
			t.Fatal(err)
		}
	}
	// Player 2 sat this round out, so they can't vote in it.
	if err := svc.Vote(ctx, actors[2], r1.ID, []BallotEntry{{SubmissionID: other(actors[2]), Points: 5}}); err == nil {
		t.Fatal("a player who skipped the round must not be able to vote")
	}
	view = must(svc.GetRound(ctx, host, r1.ID))
	if view.Round.Status != RoundVoting || view.Prompt == nil || view.Prompt.Kind != "showResults" {
		t.Fatalf("expected voting with a showResults prompt, got %s %+v", view.Round.Status, view.Prompt)
	}
	must(svc.Advance(ctx, host, r1.ID))

	// The next round waits for the one-day break; hosts can start it early.
	d := must(svc.Get(ctx, host, l.ID))
	if d.Prompt == nil || d.Prompt.Kind != "startNext" || d.Prompt.RoundID != r2.ID {
		t.Fatalf("expected a startNext prompt for round 2, got %+v", d.Prompt)
	}
	must(svc.Advance(ctx, host, r2.ID))
	if must(getRound(ctx, db, r2.ID)).Status != RoundSubmitting {
		t.Fatal("round 2 should be open")
	}
	// Skipping can't happen once a song is in, and submitting cancels a skip.
	must(svc.Submit(ctx, actors[2], r2.ID, SubmitInput{URL: "c"}))
	if skipping := must(isSkipping(ctx, db, r2.ID, actors[2].ID)); skipping {
		t.Fatal("submitting should cancel a skip")
	}
	if err := svc.SetSkip(ctx, actors[2], r2.ID, true); err == nil {
		t.Fatal("skipping with a song submitted should fail")
	}
}

func TestOnlyFullParticipantsVote(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	accts := accounts.NewService(db)
	svc := NewService(db, fakeResolver{}, &recorder{msgs: map[int64][]string{}}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	var actors []Actor
	for i := range 4 {
		u := must(accts.Create(ctx, fmt.Sprintf("fp%d", i), "", "password123", false))
		actors = append(actors, Actor{ID: u.ID})
	}
	full1, full2, partial, none := actors[0], actors[1], actors[2], actors[3]
	l := must(svc.Create(ctx, full1, LeagueInput{Name: new("Two each"), NumRounds: 1, SubmissionsPerUser: new(2),
		PointsPerVoter: new(4), MaxPointsPerSong: new(2)}))
	for _, a := range actors[1:] {
		must(svc.Invite(ctx, full1, l.ID, a.ID))
		must(svc.AcceptInvite(ctx, a, must(svc.MyInvites(ctx, a))[0].ID))
	}
	must(svc.Start(ctx, full1, l.ID, nil))
	r := must(listRounds(ctx, db, l.ID))[0]
	must(svc.Submit(ctx, full1, r.ID, SubmitInput{URL: "a1"}))
	must(svc.Submit(ctx, full1, r.ID, SubmitInput{URL: "a2"}))
	must(svc.Submit(ctx, full2, r.ID, SubmitInput{URL: "b1"}))
	must(svc.Submit(ctx, full2, r.ID, SubmitInput{URL: "b2"}))
	must(svc.Submit(ctx, partial, r.ID, SubmitInput{URL: "c1"}))
	must(svc.Advance(ctx, full1, r.ID)) // close submissions; "none" never submitted

	// Everyone can listen; the order is a shuffled playlist, identical for all.
	views := map[int64]*RoundView{}
	for _, a := range actors {
		views[a.ID] = must(svc.GetRound(ctx, a, r.ID))
		if len(views[a.ID].Entries) != 5 {
			t.Fatalf("every member should see all 5 songs, got %d", len(views[a.ID].Entries))
		}
	}
	for i, e := range views[none.ID].Entries {
		if e.Ref != views[full1.ID].Entries[i].Ref || e.Position == 0 {
			t.Fatal("playlist order should be shuffled once and the same for everyone")
		}
	}
	// Nothing in the JSON reveals sequence or timing.
	js := string(must(json.Marshal(views[none.ID].Entries)))
	if strings.Contains(js, "createdAt") || strings.Contains(js, `"position"`) {
		t.Fatalf("entries leak timing: %s", js)
	}

	// Only players who submitted every song may vote.
	if !views[full1.ID].CanVote || views[partial.ID].CanVote || views[none.ID].CanVote {
		t.Fatal("only full participants should be allowed to vote")
	}
	if views[partial.ID].VoteBlocked == "" || views[none.ID].VoteBlocked == "" {
		t.Fatal("blocked voters should be told why")
	}
	if views[full1.ID].Voters != 2 {
		t.Fatalf("expected 2 eligible voters, got %d", views[full1.ID].Voters)
	}
	ballotFor := func(a Actor) []BallotEntry {
		var out []BallotEntry
		left := 4
		for _, e := range views[a.ID].Entries {
			if !e.Mine && left > 0 {
				out = append(out, BallotEntry{SubmissionID: e.Ref, Points: 2})
				left -= 2
			}
		}
		return out
	}
	for _, a := range []Actor{partial, none} {
		if err := svc.Vote(ctx, a, r.ID, ballotFor(a)); err == nil {
			t.Fatal("players who didn't submit every song must not vote")
		}
	}
	if err := svc.Vote(ctx, full1, r.ID, ballotFor(full1)); err != nil {
		t.Fatal(err)
	}

	// During voting: live vote counts, but not who voted for what.
	mid := must(svc.GetRound(ctx, none, r.ID))
	total := 0
	for _, e := range mid.Entries {
		if e.Votes == nil || len(e.VotesFrom) != 0 {
			t.Fatalf("voting view should show counts only: %+v", e)
		}
		total += *e.Votes
	}
	if total != 2 {
		t.Fatalf("expected 2 votes counted so far, got %d", total)
	}

	// The second full participant voting completes the round early.
	if err := svc.Vote(ctx, full2, r.ID, ballotFor(full2)); err != nil {
		t.Fatal(err)
	}
	done := must(svc.GetRound(ctx, none, r.ID))
	if done.Round.Status != RoundFinished {
		t.Fatalf("round should finish once every eligible voter voted, got %s", done.Round.Status)
	}
	withVoters := 0
	for _, e := range done.Entries {
		if len(e.VotesFrom) > 0 {
			withVoters++
		}
	}
	if withVoters == 0 {
		t.Fatal("results should show who voted for what")
	}
}

func TestDraftsAndAutoSubmit(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	accts := accounts.NewService(db)
	rec := &recorder{msgs: map[int64][]string{}}
	svc := NewService(db, fakeResolver{}, rec, slog.New(slog.NewTextHandler(io.Discard, nil)))

	var actors []Actor
	for i := range 3 {
		u := must(accts.Create(ctx, fmt.Sprintf("drafter%d", i), "", "password123", false))
		actors = append(actors, Actor{ID: u.ID})
	}
	alice, bob, cara := actors[0], actors[1], actors[2]
	l := must(svc.Create(ctx, alice, LeagueInput{Name: new("Drafty"), NumRounds: 1, SubmissionsPerUser: new(2),
		PointsPerVoter: new(4), MaxPointsPerSong: new(2)}))
	for _, a := range actors[1:] {
		must(svc.Invite(ctx, alice, l.ID, a.ID))
		must(svc.AcceptInvite(ctx, a, must(svc.MyInvites(ctx, a))[0].ID))
	}
	r := must(listRounds(ctx, db, l.ID))[0]

	// Drafts work before the round opens, but can't be submitted yet.
	d1 := must(svc.CreateDraft(ctx, alice, r.ID, DraftInput{URL: new("a1"), Note: new("opener")}))
	if !d1.Complete() {
		t.Fatal("a resolvable link should make a complete draft")
	}
	if _, err := svc.SubmitDraft(ctx, alice, d1.Ref); err == nil {
		t.Fatal("drafts can't be submitted before the round opens")
	}
	bad := must(svc.CreateDraft(ctx, alice, r.ID, DraftInput{URL: new("not-a-song")}))
	if bad.Complete() || bad.Problem == "" {
		t.Fatalf("an unresolvable link should be saved with a problem: %+v", bad)
	}
	d2 := must(svc.UpdateDraft(ctx, alice, bad.Ref, DraftInput{URL: new("a2")}))
	if !d2.Complete() || d2.Problem != "" {
		t.Fatal("fixing the link should complete the draft")
	}
	ordered := must(svc.ReorderDrafts(ctx, alice, r.ID, []string{d2.Ref, d1.Ref}))
	if ordered[0].Ref != d2.Ref {
		t.Fatal("reorder should put the second draft first")
	}

	must(svc.Start(ctx, alice, l.ID, nil))
	if err := accts.SetAutoSubmit(ctx, alice.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := accts.SetAutoSubmit(ctx, cara.ID, true); err != nil {
		t.Fatal(err)
	}
	// Cara's second draft is the same song Bob is about to submit.
	must(svc.CreateDraft(ctx, cara, r.ID, DraftInput{URL: new("c1")}))
	must(svc.CreateDraft(ctx, cara, r.ID, DraftInput{URL: new("b1")}))

	// Drafts are private.
	if len(must(svc.GetRound(ctx, bob, r.ID)).MyDrafts) != 0 {
		t.Fatal("other players must not see someone's drafts")
	}
	if len(must(svc.GetRound(ctx, alice, r.ID)).MyDrafts) != 2 {
		t.Fatal("alice should see her drafts")
	}

	// Bob submits both songs. Alice and Cara have enough drafts, so everyone
	// counts as in; when the host starts voting, drafts are auto-submitted.
	must(svc.Submit(ctx, bob, r.ID, SubmitInput{URL: "b1"}))
	must(svc.Submit(ctx, bob, r.ID, SubmitInput{URL: "b2"}))
	v := must(svc.GetRound(ctx, bob, r.ID))
	if len(v.AutoReady) != 2 || len(v.Submitted) != 1 || len(v.Waiting) != 0 {
		t.Fatalf("alice and cara should show as auto-submitting: %+v %+v %+v", v.Submitted, v.AutoReady, v.Waiting)
	}
	must(svc.Advance(ctx, alice, r.ID))
	v = must(svc.GetRound(ctx, alice, r.ID))
	if v.Round.Status != RoundVoting {
		t.Fatalf("round should move to voting, got %s", v.Round.Status)
	}
	counts := map[string]int{}
	for _, e := range must(svc.GetRound(ctx, bob, r.ID)).Entries {
		counts[e.Title]++
	}
	if counts["Song a1"] != 1 || counts["Song a2"] != 1 || counts["Song c1"] != 0 {
		t.Fatalf("alice's drafts should be in and cara's (clashing) should not: %v", counts)
	}
	if !v.CanVote {
		t.Fatal("alice's auto-submitted songs make her a full participant")
	}
	cv := must(svc.GetRound(ctx, cara, r.ID))
	if cv.CanVote {
		t.Fatal("cara's auto-submit failed, so she can't vote")
	}
	if !slices.ContainsFunc(rec.msgs[cara.ID], func(m string) bool { return strings.Contains(m, "didn't go through") }) {
		t.Fatalf("cara should be told auto-submit failed: %v", rec.msgs[cara.ID])
	}
	if !slices.ContainsFunc(rec.msgs[alice.ID], func(m string) bool { return strings.Contains(m, "drafts were submitted") }) {
		t.Fatalf("alice should be told her drafts went in: %v", rec.msgs[alice.ID])
	}
}

func TestBallotDrafts(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	accts := accounts.NewService(db)
	rec := &recorder{msgs: map[int64][]string{}}
	svc := NewService(db, fakeResolver{}, rec, slog.New(slog.NewTextHandler(io.Discard, nil)))
	clk := &clock{t: time.Unix(1_700_000_000, 0)}
	svc.now = clk.now

	var actors []Actor
	for i := range 3 {
		u := must(accts.Create(ctx, fmt.Sprintf("balloter%d", i), "", "password123", false))
		actors = append(actors, Actor{ID: u.ID})
	}
	sure, drafter, idle := actors[0], actors[1], actors[2]
	l := must(svc.Create(ctx, sure, LeagueInput{Name: new("Ballots"), NumRounds: 1, PointsPerVoter: new(4), MaxPointsPerSong: new(3),
		SubmissionSecs: new(int64(86400)), VotingSecs: new(int64(86400))}))
	for _, a := range actors[1:] {
		must(svc.Invite(ctx, sure, l.ID, a.ID))
		must(svc.AcceptInvite(ctx, a, must(svc.MyInvites(ctx, a))[0].ID))
	}
	must(svc.Start(ctx, sure, l.ID, nil))
	r := must(listRounds(ctx, db, l.ID))[0]
	for i, a := range actors {
		must(svc.Submit(ctx, a, r.ID, SubmitInput{URL: fmt.Sprintf("s%d", i)}))
	}
	must(svc.Advance(ctx, sure, r.ID))
	others := func(a Actor) []string {
		var out []string
		for _, e := range must(svc.GetRound(ctx, a, r.ID)).Entries {
			if !e.Mine {
				out = append(out, e.Ref)
			}
		}
		return out
	}

	// A draft may be partial but can't go over the budget.
	o := others(drafter)
	if err := svc.SaveBallotDraft(ctx, drafter, r.ID, []BallotEntry{{o[0], 3}, {o[1], 3}}); err == nil {
		t.Fatal("drafts must not exceed the points budget")
	}
	if err := svc.SaveBallotDraft(ctx, drafter, r.ID, []BallotEntry{{o[0], 2}}); err != nil {
		t.Fatal(err)
	}
	if d := must(svc.GetRound(ctx, drafter, r.ID)).MyBallotDraft; len(d) != 1 || d[0].Points != 2 {
		t.Fatalf("the drafter should get their draft back, got %+v", d)
	}
	if len(must(svc.GetRound(ctx, sure, r.ID)).MyBallotDraft) != 0 {
		t.Fatal("drafts are private")
	}
	for _, e := range must(svc.GetRound(ctx, sure, r.ID)).Entries {
		if *e.Votes != 0 {
			t.Fatal("draft votes must not show in the live counts")
		}
	}

	// Submitting a ballot clears that player's draft.
	so := others(sure)
	if err := svc.SaveBallotDraft(ctx, sure, r.ID, []BallotEntry{{so[0], 1}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Vote(ctx, sure, r.ID, []BallotEntry{{so[0], 2}, {so[1], 2}}); err != nil {
		t.Fatal(err)
	}
	if len(must(svc.GetRound(ctx, sure, r.ID)).MyBallotDraft) != 0 {
		t.Fatal("submitting should clear the draft")
	}

	// Voting closes: the drafter's partial draft is published as-is.
	clk.add(2 * 86400 * time.Second)
	if err := svc.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	v := must(svc.GetRound(ctx, drafter, r.ID))
	if v.Round.Status != RoundFinished {
		t.Fatalf("round should be finished, got %s", v.Round.Status)
	}
	draftedFor := false
	for _, e := range v.Entries {
		for _, vf := range e.VotesFrom {
			if vf.User.ID == drafter.ID && vf.Points == 2 {
				draftedFor = true
			}
		}
		if e.Submitter.ID == drafter.ID && e.Score.Penalized {
			t.Fatal("a published draft counts as voting")
		}
		if e.Submitter.ID == idle.ID && !e.Score.Penalized {
			t.Fatal("the player with no ballot or draft didn't vote")
		}
	}
	if !draftedFor {
		t.Fatal("the drafter's 2 points should have been published")
	}
	if !slices.ContainsFunc(rec.msgs[drafter.ID], func(m string) bool { return strings.Contains(m, "draft votes were counted") }) {
		t.Fatalf("the drafter should be told: %v", rec.msgs[drafter.ID])
	}
}

func TestCopyRoundsAndVisitorRules(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	accts := accounts.NewService(db)
	svc := NewService(db, fakeResolver{}, &recorder{msgs: map[int64][]string{}}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	var actors []Actor
	for i := range 4 {
		u := must(accts.Create(ctx, fmt.Sprintf("vis%d", i), "", "password123", false))
		actors = append(actors, Actor{ID: u.ID})
	}
	host, player, visitor, other := actors[0], actors[1], actors[2], actors[3]

	pub := must(svc.Create(ctx, host, LeagueInput{Name: new("Open House"), IsPublic: new(true),
		Rounds: []RoundInput{{Title: new("Rainy days"), Description: new("Grey skies")}, {Title: new("Road trips")}}}))
	secret := must(svc.Create(ctx, other, LeagueInput{Name: new("Secret"), Rounds: []RoundInput{{Title: new("Hidden theme")}}}))
	mine := must(svc.Create(ctx, visitor, LeagueInput{Name: new("Mine"), SubmissionSecs: new(int64(7200)), VotingSecs: new(int64(3600))}))

	// Copy from a public league: themes come along, windows use the target's.
	src := must(listRounds(ctx, db, pub.ID))
	copied := must(svc.CopyRounds(ctx, visitor, mine.ID, []int64{src[0].ID, src[1].ID}))
	if len(copied) != 2 || copied[0].Title != "Rainy days" || copied[0].Description != "Grey skies" || copied[0].SubmissionSecs != 7200 {
		t.Fatalf("unexpected copies: %+v", copied)
	}
	if len(must(listRounds(ctx, db, mine.ID))) != 3 {
		t.Fatal("copies should be appended after the existing round")
	}
	// Can't copy from a private league you're not in, or into one you don't host.
	if _, err := svc.CopyRounds(ctx, visitor, mine.ID, []int64{must(listRounds(ctx, db, secret.ID))[0].ID}); err == nil {
		t.Fatal("copying from a private league should fail")
	}
	if _, err := svc.CopyRounds(ctx, player, mine.ID, []int64{src[0].ID}); err == nil {
		t.Fatal("only hosts can add rounds")
	}

	// Play one round in the public league so there are results to hide.
	must(svc.Invite(ctx, host, pub.ID, player.ID))
	must(svc.AcceptInvite(ctx, player, must(svc.MyInvites(ctx, player))[0].ID))
	must(svc.Start(ctx, host, pub.ID, nil))
	r := src[0]
	must(svc.Submit(ctx, host, r.ID, SubmitInput{URL: "h"}))
	must(svc.Submit(ctx, player, r.ID, SubmitInput{URL: "p"}))
	must(svc.Advance(ctx, host, r.ID))
	for _, a := range []Actor{host, player} {
		for _, e := range must(svc.GetRound(ctx, a, r.ID)).Entries {
			if !e.Mine {
				must(svc.AddComment(ctx, a, e.Ref, "nice pick", VisibleImmediately))
				if err := svc.Vote(ctx, a, r.ID, []BallotEntry{{e.Ref, 5}}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	// Defaults: visitors see players, standings and results, but not comments.
	d := must(svc.Get(ctx, visitor, pub.ID))
	if !d.Visitor || len(d.Members) != 2 || len(d.Standings) == 0 {
		t.Fatalf("visitor defaults wrong: visitor=%v members=%d standings=%d", d.Visitor, len(d.Members), len(d.Standings))
	}
	rv := must(svc.GetRound(ctx, visitor, r.ID))
	if len(rv.Entries) != 2 || len(rv.Entries[0].Comments) != 0 {
		t.Fatal("visitors should see results without comments by default")
	}
	if len(must(svc.GetRound(ctx, player, r.ID)).Entries[0].Comments) == 0 {
		t.Fatal("members always see comments")
	}

	// Lock it down.
	must(svc.Update(ctx, host, pub.ID, LeagueInput{AcceptingRequests: new(false), PublicMembers: new(false),
		PublicStandings: new(false), PublicResults: new(false)}))
	d = must(svc.Get(ctx, visitor, pub.ID))
	if len(d.Members) != 0 || len(d.Standings) != 0 || d.MemberCount != 2 {
		t.Fatal("hidden players and standings should not be sent to visitors")
	}
	if len(must(svc.GetRound(ctx, visitor, r.ID)).Entries) != 0 {
		t.Fatal("hidden results should not be sent to visitors")
	}
	if stats := must(svc.UserStats(ctx, visitor, host.ID)); len(stats.PerLeague) != 0 || !stats.HiddenLeagueNote {
		t.Fatal("profile pages should respect hidden results")
	}
	if _, err := svc.RequestJoin(ctx, visitor, pub.ID, "hi"); err == nil {
		t.Fatal("join requests should be refused when the league isn't taking them")
	}
	// Invites still work.
	if _, err := svc.Invite(ctx, host, pub.ID, visitor.ID); err != nil {
		t.Fatal(err)
	}

	// Comments can be made public.
	must(svc.Update(ctx, host, pub.ID, LeagueInput{PublicResults: new(true), PublicComments: new(true)}))
	if len(must(svc.GetRound(ctx, other, r.ID)).Entries[0].Comments) == 0 {
		t.Fatal("public comments should be visible to visitors")
	}
}

func TestCopyRoundsIntoRunningIndefiniteLeague(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	accts := accounts.NewService(db)
	svc := NewService(db, fakeResolver{}, &recorder{msgs: map[int64][]string{}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	host := Actor{ID: must(accts.Create(ctx, "forever", "", "password123", false)).ID}
	other := Actor{ID: must(accts.Create(ctx, "elsewhere", "", "password123", false)).ID}

	pub := must(svc.Create(ctx, other, LeagueInput{Name: new("Idea Bank"), IsPublic: new(true),
		Rounds: []RoundInput{{Title: new("Deep cuts")}, {Title: new("One-hit wonders")}}}))
	src := must(listRounds(ctx, db, pub.ID))

	// An indefinite league that has started and used up its only round.
	l := must(svc.Create(ctx, host, LeagueInput{Name: new("Forever"), Indefinite: new(true), NumRounds: 1}))
	must(svc.Start(ctx, host, l.ID, nil))
	only := must(listRounds(ctx, db, l.ID))[0]
	must(svc.Advance(ctx, host, only.ID)) // no songs, so the round is skipped and finishes
	if got := must(getLeague(ctx, db, l.ID)); got.Status != LeagueActive {
		t.Fatalf("an indefinite league should stay active with no rounds left, got %s", got.Status)
	}

	copied := must(svc.CopyRounds(ctx, host, l.ID, []int64{src[0].ID, src[1].ID}))
	if len(copied) != 2 {
		t.Fatalf("expected 2 copied rounds, got %d", len(copied))
	}
	rounds := must(listRounds(ctx, db, l.ID))
	if rounds[1].Title != "Deep cuts" || rounds[1].Status != RoundSubmitting {
		t.Fatalf("the first copied round should open right away, got %q %s", rounds[1].Title, rounds[1].Status)
	}
	if rounds[2].Status != RoundUpcoming || rounds[2].OpensAt == nil {
		t.Fatal("the second copied round should be scheduled after it")
	}
}
