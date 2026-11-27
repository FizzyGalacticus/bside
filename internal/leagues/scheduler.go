package leagues

import (
	"context"
	"fmt"
	"time"

	"github.com/FizzyGalacticus/bside/internal/notify"
	"github.com/FizzyGalacticus/bside/internal/store"
)

// Run drives round transitions until ctx is cancelled.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := s.Tick(ctx); err != nil && ctx.Err() == nil {
			s.log.Error("scheduler tick", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick advances every active league whose deadlines have passed.
func (s *Service) Tick(ctx context.Context) error {
	ids, err := queryIDs(ctx, s.db, `SELECT id FROM leagues WHERE status = ?`, LeagueActive)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.AdvanceLeague(ctx, id); err != nil {
			s.log.Error("advance league", "league", id, "err", err)
		}
	}
	return nil
}

// event is a notification produced by a transition, sent after commit.
type event struct {
	to  []int64
	msg notify.Message
}

// AdvanceLeague applies every transition that is due for a league: opening
// rounds, closing submissions, publishing results, sending reminders and
// finishing the league.
func (s *Service) AdvanceLeague(ctx context.Context, leagueID int64) error {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	// Several transitions can be due at once (e.g. results published and the
	// next round opening immediately), so loop until nothing changes.
	for range 2*maxRounds + 2 {
		var events []event
		var changed, finished bool
		err := s.db.InTx(ctx, func(tx store.Querier) error {
			var err error
			changed, finished, events, err = s.step(ctx, tx, leagueID)
			return err
		})
		if err != nil {
			return err
		}
		for _, e := range events {
			s.notify(ctx, e.to, e.msg)
		}
		if finished {
			s.announceLeagueFinished(ctx, leagueID)
		}
		if !changed {
			return nil
		}
	}
	return nil
}

func (s *Service) step(ctx context.Context, tx store.Querier, leagueID int64) (changed, finished bool, events []event, err error) {
	l, err := getLeague(ctx, tx, leagueID)
	if err != nil || l.Status != LeagueActive {
		return false, false, nil, err
	}
	rounds, err := listRounds(ctx, tx, leagueID)
	if err != nil {
		return false, false, nil, err
	}
	var r *Round
	for i := range rounds {
		if rounds[i].Status != RoundFinished {
			r = &rounds[i]
			break
		}
	}
	if r == nil {
		if l.Indefinite || len(rounds) == 0 {
			return false, false, nil, nil
		}
		return true, true, nil, s.finishLeague(ctx, tx, leagueID)
	}
	members, err := memberIDs(ctx, tx, leagueID)
	if err != nil {
		return false, false, nil, err
	}
	now := s.unix()
	label := fmt.Sprintf("%s · %s", l.Name, r.Title)

	switch r.Status {
	case RoundUpcoming:
		if r.OpensAt == nil || *r.OpensAt > now {
			return false, false, nil, nil
		}
		subDue, voteDue := now+r.SubmissionSecs, now+r.SubmissionSecs+r.VotingSecs
		if _, err := tx.Exec(ctx, `UPDATE rounds SET status = ?, opens_at = ?, submissions_due_at = ?, votes_due_at = ? WHERE id = ? AND status = ?`,
			RoundSubmitting, now, subDue, voteDue, r.ID, RoundUpcoming); err != nil {
			return false, false, nil, err
		}
		p, err := loadProgress(ctx, tx, l, r, members)
		if err != nil {
			return false, false, nil, err
		}
		events = append(events, event{p.active, notify.Message{
			Title: label + " is open",
			Body:  "Submit your song, or skip this round if you're busy. Submissions close " + relative(subDue, now) + ".",
			Link:  roundLink(r.ID),
		}})
		return true, false, events, s.reschedule(ctx, tx, leagueID)

	case RoundSubmitting:
		p, err := loadProgress(ctx, tx, l, r, members)
		if err != nil {
			return false, false, nil, err
		}
		// Voting never starts early on its own: when everyone is in, hosts
		// get a notification and a button to start it.
		if *r.SubmissionsDueAt > now {
			if p.allSubmitted && !r.ReadySub {
				ev, err := s.readyNotice(ctx, tx, r, "ready_sub_notified", notify.Message{
					Title: label + ": everyone has submitted",
					Body:  "Start listening and voting now, or wait for the deadline.",
					Link:  roundLink(r.ID),
				})
				if err != nil {
					return false, false, nil, err
				}
				events = append(events, ev)
			}
			done := map[int64]int{}
			for uid, n := range p.submitted {
				done[uid] = n
			}
			for _, uid := range p.autoReady {
				done[uid] = 1 // their drafts are lined up
			}
			_, _, rem, err := s.remind(ctx, tx, l, r, p.active, done, now)
			return false, false, append(events, rem...), err
		}
		autoEvents, err := s.runAutoSubmit(ctx, tx, l, r, p)
		if err != nil {
			return false, false, nil, err
		}
		events = append(events, autoEvents...)
		if sumCounts(p.submitted) == 0 {
			if _, err := tx.Exec(ctx, `UPDATE rounds SET status = ?, submissions_due_at = ?, votes_due_at = ? WHERE id = ?`,
				RoundFinished, now, now, r.ID); err != nil {
				return false, false, nil, err
			}
			events = append(events, event{members, notify.Message{
				Title: label + " was skipped",
				Body:  "Nobody submitted a song this round.",
				Link:  leagueLink(leagueID),
			}})
			return true, false, events, s.reschedule(ctx, tx, leagueID)
		}
		if err := shufflePlaylist(ctx, tx, r.ID); err != nil {
			return false, false, nil, err
		}
		voteDue := now + r.VotingSecs
		if _, err := tx.Exec(ctx, `UPDATE rounds SET status = ?, submissions_due_at = ?, votes_due_at = ? WHERE id = ?`,
			RoundVoting, now, voteDue, r.ID); err != nil {
			return false, false, nil, err
		}
		events = append(events, event{members, notify.Message{
			Title: label + ": time to listen and vote",
			Body:  "The playlist is ready. Voting closes " + relative(voteDue, now) + ".",
			Link:  roundLink(r.ID),
		}})
		return true, false, events, s.reschedule(ctx, tx, leagueID)

	case RoundVoting:
		p, err := loadProgress(ctx, tx, l, r, members)
		if err != nil {
			return false, false, nil, err
		}
		if *r.VotesDueAt > now && !(l.EarlyAdvance && p.allVoted) {
			if p.allVoted && !r.ReadyVote {
				ev, err := s.readyNotice(ctx, tx, r, "ready_vote_notified", notify.Message{
					Title: label + ": all votes are in",
					Body:  "Show the results now, or wait for the deadline.",
					Link:  roundLink(r.ID),
				})
				if err != nil {
					return false, false, nil, err
				}
				events = append(events, ev)
			}
			_, _, rem, err := s.remind(ctx, tx, l, r, p.voters, p.voted, now)
			return false, false, append(events, rem...), err
		}
		draftEvents, err := s.publishVoteDrafts(ctx, tx, l, r, p)
		if err != nil {
			return false, false, nil, err
		}
		events = append(events, draftEvents...)
		if _, err := tx.Exec(ctx, `UPDATE rounds SET status = ?, votes_due_at = ? WHERE id = ?`, RoundFinished, now, r.ID); err != nil {
			return false, false, nil, err
		}
		events = append(events, event{members, notify.Message{
			Title: label + ": results are in",
			Body:  "See who won the round and read the comments.",
			Link:  roundLink(r.ID),
		}})
		return true, false, events, s.reschedule(ctx, tx, leagueID)
	}
	return false, false, nil, nil
}

// readyNotice marks a round's "everyone is done" flag and returns a
// notification for its hosts.
func (s *Service) readyNotice(ctx context.Context, tx store.Querier, r *Round, col string, msg notify.Message) (event, error) {
	if _, err := tx.Exec(ctx, `UPDATE rounds SET `+col+` = ? WHERE id = ?`, true, r.ID); err != nil {
		return event{}, err
	}
	hosts, err := hostIDs(ctx, tx, r.LeagueID)
	return event{hosts, msg}, err
}

// reminderWindow is how long before a deadline reminders go out. Short
// windows get no reminder at all.
func reminderWindow(phaseSecs int64) int64 {
	if phaseSecs < 2*3600 {
		return 0
	}
	return min(24*3600, phaseSecs/4)
}

// remind nudges members who haven't acted yet as a deadline approaches.
// done maps user id to how many things they've already done this phase.
func (s *Service) remind(ctx context.Context, tx store.Querier, l *League, r *Round, members []int64, done map[int64]int, now int64) (bool, bool, []event, error) {
	var due, phaseSecs int64
	var col, verb string
	switch r.Status {
	case RoundSubmitting:
		if r.RemindedSub {
			return false, false, nil, nil
		}
		due, phaseSecs, col, verb = *r.SubmissionsDueAt, r.SubmissionSecs, "reminded_sub", "submit your song"
	default:
		if r.RemindedVote {
			return false, false, nil, nil
		}
		due, phaseSecs, col, verb = *r.VotesDueAt, r.VotingSecs, "reminded_vote", "vote"
	}
	window := reminderWindow(phaseSecs)
	if window == 0 || due-now > window {
		return false, false, nil, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE rounds SET `+col+` = ? WHERE id = ?`, true, r.ID); err != nil {
		return false, false, nil, err
	}
	var slackers []int64
	for _, m := range members {
		if done[m] == 0 {
			slackers = append(slackers, m)
		}
	}
	return false, false, []event{{slackers, notify.Message{
		Title: fmt.Sprintf("%s · %s: closing soon", l.Name, r.Title),
		Body:  fmt.Sprintf("Don't forget to %s. The deadline is %s.", verb, relative(due, now)),
		Link:  roundLink(r.ID),
	}}}, nil
}

func countsByUser(ctx context.Context, q store.Querier, query string, args ...any) (map[int64]int, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

func (s *Service) finishLeague(ctx context.Context, tx store.Querier, leagueID int64) error {
	_, err := tx.Exec(ctx, `UPDATE leagues SET status = ?, finished_at = ? WHERE id = ?`, LeagueFinished, s.unix(), leagueID)
	return err
}

func (s *Service) announceLeagueFinished(ctx context.Context, leagueID int64) {
	l, err := getLeague(ctx, s.db, leagueID)
	if err != nil {
		s.log.Error("load finished league", "league", leagueID, "err", err)
		return
	}
	body := "Thanks for playing!"
	if res, err := s.leagueResults(ctx, l); err == nil {
		var winners []string
		for _, st := range res.Standings {
			if st.Rank == 1 && st.Points > 0 {
				winners = append(winners, st.User.DisplayName)
			}
		}
		if len(winners) > 0 {
			body = "Winner: " + joinNames(winners) + ". " + body
		}
	}
	s.notifyMembers(ctx, leagueID, 0, notify.Message{
		Title: l.Name + " has finished",
		Body:  body,
		Link:  leagueLink(leagueID),
	})
}

func joinNames(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	out := ""
	for i, n := range names {
		switch {
		case i == 0:
			out = n
		case i == len(names)-1:
			out += " and " + n
		default:
			out += ", " + n
		}
	}
	return out
}

func sumCounts(m map[int64]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}
