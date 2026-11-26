package leagues

import (
	"context"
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
	tables := []string{"round_skips", "user_identities", "push_subscriptions", "notifications", "comments", "votes", "submissions", "rounds", "invites",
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
	subIDs := map[int64]int64{}
	for i, a := range actors {
		sub := must(svc.Submit(ctx, a, r1.ID, SubmitInput{URL: fmt.Sprintf("song%d", i)}))
		subIDs[a.ID] = sub.ID
	}
	if _, err := svc.Submit(ctx, actors[0], r1.ID, SubmitInput{URL: "extra"}); err == nil {
		t.Fatal("expected submission limit / phase error")
	}
	view := must(svc.GetRound(ctx, actors[1], r1.ID))
	if view.Round.Status != RoundVoting {
		t.Fatalf("round should be voting after everyone submitted, got %s", view.Round.Status)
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
		if e.ID == subIDs[actors[1].ID] {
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
		if e.ID == subIDs[actors[1].ID] && (len(e.Comments) != 2 || e.Comments[0].Author == nil) {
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

	other := func(a Actor) int64 {
		for _, e := range must(svc.GetRound(ctx, a, r1.ID)).Entries {
			if !e.Mine {
				return e.ID
			}
		}
		return 0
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
