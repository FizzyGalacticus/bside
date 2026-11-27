package leagues

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/music"
	"github.com/FizzyGalacticus/bside/internal/notify"
	"github.com/FizzyGalacticus/bside/internal/store"
)

const maxDraftsPerRound = 20

// Draft is a private, auto-saved song pick for a round. Only its owner ever
// sees it. Track is nil until the link resolves to a song.
type Draft struct {
	ID        int64        `json:"-"`
	Ref       string       `json:"id"`
	RoundID   int64        `json:"roundId"`
	UserID    int64        `json:"-"`
	URL       string       `json:"url"`
	Note      string       `json:"note"`
	Title     string       `json:"title"`  // override
	Artist    string       `json:"artist"` // override
	Track     *music.Track `json:"track"`
	Problem   string       `json:"problem,omitempty"` // why the link didn't resolve
	Position  int          `json:"-"`
	UpdatedAt int64        `json:"updatedAt"`
}

// Complete reports whether the draft can be submitted.
func (d *Draft) Complete() bool { return d.Track != nil }

// submittable returns the track to submit, with the owner's overrides.
func (d *Draft) submittable() *music.Track {
	t := *d.Track
	if d.Title != "" {
		t.Title = d.Title
	}
	if d.Artist != "" {
		t.Artist = d.Artist
	}
	return &t
}

const draftCols = `id, ref, round_id, user_id, input_url, note, title_override, artist_override, provider, provider_id,
	url, embed_url, title, artist, artwork_url, duration_ms, problem, position, updated_at`

func scanDraft(row rowScanner) (*Draft, error) {
	var d Draft
	var t music.Track
	err := row.Scan(&d.ID, &d.Ref, &d.RoundID, &d.UserID, &d.URL, &d.Note, &d.Title, &d.Artist, &t.Provider,
		&t.ProviderID, &t.URL, &t.EmbedURL, &t.Title, &t.Artist, &t.ArtworkURL, &t.DurationMS, &d.Problem, &d.Position, &d.UpdatedAt)
	if err != nil {
		return nil, store.NotFound(err)
	}
	if t.Provider != "" {
		d.Track = &t
	}
	return &d, nil
}

func listDrafts(ctx context.Context, q store.Querier, roundID, userID int64) ([]Draft, error) {
	rows, err := q.Query(ctx, `SELECT `+draftCols+` FROM submission_drafts WHERE round_id = ? AND user_id = ?
		ORDER BY position, id`, roundID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Draft{}
	for rows.Next() {
		d, err := scanDraft(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

func (s *Service) ownDraft(ctx context.Context, actor Actor, ref string) (*Draft, *Round, access, error) {
	d, err := scanDraft(s.db.QueryRow(ctx, `SELECT `+draftCols+` FROM submission_drafts WHERE ref = ?`, ref))
	if err != nil || d.UserID != actor.ID {
		return nil, nil, access{}, apperr.NotFound("draft not found")
	}
	r, a, err := s.roundAccess(ctx, actor, d.RoundID, false)
	return d, r, a, err
}

// DraftInput carries the fields of a draft; nil fields are unchanged.
type DraftInput struct {
	URL    *string `json:"url"`
	Note   *string `json:"note"`
	Title  *string `json:"title"`
	Artist *string `json:"artist"`
}

func draftEditable(r *Round) error {
	if r.Status != RoundUpcoming && r.Status != RoundSubmitting {
		return apperr.Conflict("submissions for this round have closed")
	}
	return nil
}

// apply copies input into d and re-resolves the link when it changed.
func (s *Service) applyDraft(ctx context.Context, d *Draft, in DraftInput) error {
	linkChanged := false
	if in.URL != nil {
		u := strings.TrimSpace(*in.URL)
		linkChanged = u != d.URL
		d.URL = u
	}
	setIf(&d.Note, in.Note)
	setIf(&d.Title, in.Title)
	setIf(&d.Artist, in.Artist)
	d.Note, d.Title, d.Artist = strings.TrimSpace(d.Note), strings.TrimSpace(d.Title), strings.TrimSpace(d.Artist)
	switch {
	case utf8.RuneCountInString(d.Note) > 1000:
		return apperr.BadRequest("notes are limited to 1000 characters")
	case len(d.URL) > 2000 || utf8.RuneCountInString(d.Title) > 300 || utf8.RuneCountInString(d.Artist) > 300:
		return apperr.BadRequest("that's too long")
	}
	if !linkChanged {
		return nil
	}
	d.Track, d.Problem = nil, ""
	if d.URL == "" {
		return nil
	}
	t, err := s.resolver.Resolve(ctx, d.URL)
	if err != nil {
		var e *apperr.Error
		if errors.As(err, &e) {
			d.Problem = e.Message
			return nil
		}
		d.Problem = "couldn't look up that link right now"
		return nil
	}
	d.Track = t
	return nil
}

func (s *Service) storeDraft(ctx context.Context, q store.Querier, d *Draft) error {
	t := d.Track
	if t == nil {
		t = &music.Track{}
	}
	d.UpdatedAt = s.unix()
	_, err := q.Exec(ctx, `UPDATE submission_drafts SET input_url = ?, note = ?, title_override = ?, artist_override = ?,
		provider = ?, provider_id = ?, url = ?, embed_url = ?, title = ?, artist = ?, artwork_url = ?, duration_ms = ?,
		problem = ?, updated_at = ? WHERE id = ?`,
		d.URL, d.Note, d.Title, d.Artist, t.Provider, t.ProviderID, t.URL, t.EmbedURL, t.Title, t.Artist,
		t.ArtworkURL, t.DurationMS, d.Problem, d.UpdatedAt, d.ID)
	return err
}

// CreateDraft starts a new draft (it may be empty) for a round that hasn't
// closed submissions yet.
func (s *Service) CreateDraft(ctx context.Context, actor Actor, roundID int64, in DraftInput) (*Draft, error) {
	r, a, err := s.roundAccess(ctx, actor, roundID, false)
	if err != nil {
		return nil, err
	}
	if !a.member() {
		return nil, apperr.Forbidden("only league members can draft songs")
	}
	if err := draftEditable(r); err != nil {
		return nil, err
	}
	d := &Draft{RoundID: roundID, UserID: actor.ID, Ref: store.RandomRef()}
	if err := s.applyDraft(ctx, d, in); err != nil {
		return nil, err
	}
	err = s.db.InTx(ctx, func(tx store.Querier) error {
		var n, maxPos int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*), COALESCE(MAX(position), 0) FROM submission_drafts WHERE round_id = ? AND user_id = ?`,
			roundID, actor.ID).Scan(&n, &maxPos); err != nil {
			return err
		}
		if n >= maxDraftsPerRound {
			return apperr.Conflict("you can keep at most %d drafts per round", maxDraftsPerRound)
		}
		d.Position = maxPos + 1
		now := s.unix()
		id, err := tx.Insert(ctx, `INSERT INTO submission_drafts (ref, round_id, user_id, input_url, note, title_override,
			artist_override, provider, provider_id, url, embed_url, title, artist, artwork_url, duration_ms, problem,
			position, created_at, updated_at) VALUES (?, ?, ?, '', '', '', '', '', '', '', '', '', '', '', 0, '', ?, ?, ?)`,
			d.Ref, roundID, actor.ID, d.Position, now, now)
		if err != nil {
			return err
		}
		d.ID = id
		return s.storeDraft(ctx, tx, d)
	})
	return d, err
}

// UpdateDraft saves changes to a draft (called as the player types).
func (s *Service) UpdateDraft(ctx context.Context, actor Actor, ref string, in DraftInput) (*Draft, error) {
	d, r, _, err := s.ownDraft(ctx, actor, ref)
	if err != nil {
		return nil, err
	}
	if err := draftEditable(r); err != nil {
		return nil, err
	}
	if err := s.applyDraft(ctx, d, in); err != nil {
		return nil, err
	}
	return d, s.storeDraft(ctx, s.db, d)
}

// DeleteDraft discards a draft.
func (s *Service) DeleteDraft(ctx context.Context, actor Actor, ref string) error {
	d, _, _, err := s.ownDraft(ctx, actor, ref)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `DELETE FROM submission_drafts WHERE id = ?`, d.ID)
	return err
}

// ReorderDrafts sets the order of the actor's drafts for a round; the top
// ones are what auto-submit uses.
func (s *Service) ReorderDrafts(ctx context.Context, actor Actor, roundID int64, refs []string) ([]Draft, error) {
	return listDraftsAfter(ctx, s, actor, roundID, func(tx store.Querier, drafts []Draft) error {
		byRef := map[string]int64{}
		for _, d := range drafts {
			byRef[d.Ref] = d.ID
		}
		if len(refs) != len(drafts) {
			return apperr.BadRequest("the new order must list every draft exactly once")
		}
		for i, ref := range refs {
			id, ok := byRef[ref]
			if !ok {
				return apperr.BadRequest("the new order must list every draft exactly once")
			}
			delete(byRef, ref)
			if _, err := tx.Exec(ctx, `UPDATE submission_drafts SET position = ? WHERE id = ?`, i+1, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func listDraftsAfter(ctx context.Context, s *Service, actor Actor, roundID int64, fn func(tx store.Querier, drafts []Draft) error) ([]Draft, error) {
	if _, _, err := s.roundAccess(ctx, actor, roundID, false); err != nil {
		return nil, err
	}
	err := s.db.InTx(ctx, func(tx store.Querier) error {
		drafts, err := listDrafts(ctx, tx, roundID, actor.ID)
		if err != nil {
			return err
		}
		return fn(tx, drafts)
	})
	if err != nil {
		return nil, err
	}
	return listDrafts(ctx, s.db, roundID, actor.ID)
}

// SubmitDraft turns a draft into a real submission.
func (s *Service) SubmitDraft(ctx context.Context, actor Actor, ref string) (*Submission, error) {
	d, r, a, err := s.ownDraft(ctx, actor, ref)
	if err != nil {
		return nil, err
	}
	if !a.member() {
		return nil, apperr.Forbidden("only league members can submit")
	}
	if r.Status != RoundSubmitting {
		return nil, apperr.Conflict("this round isn't accepting submissions yet")
	}
	if !d.Complete() {
		return nil, apperr.BadRequest("add a working song link to this draft first")
	}
	var id int64
	err = s.db.InTx(ctx, func(tx store.Querier) error {
		var err error
		if id, err = s.insertSubmission(ctx, tx, a.league, r.ID, actor.ID, d.submittable(), d.Note); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM submission_drafts WHERE id = ?`, d.ID)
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

// autoSubmitCounts maps each player with auto-submit on to how many complete
// drafts they have for the round.
func autoSubmitCounts(ctx context.Context, q store.Querier, roundID int64) (map[int64]int, error) {
	return countsByUser(ctx, q, `SELECT d.user_id, COUNT(*) FROM submission_drafts d JOIN users u ON u.id = d.user_id
		WHERE d.round_id = ? AND d.provider <> '' AND u.auto_submit = ? GROUP BY d.user_id`, roundID, true)
}

// runAutoSubmit submits the top drafts of every player in p.autoReady, as
// the round's submissions close. It is all-or-nothing per player: if any of
// their drafts can't be submitted (e.g. someone already submitted that
// song), none are, and the player is told why.
func (s *Service) runAutoSubmit(ctx context.Context, tx store.Querier, l *League, r *Round, p *progress) ([]event, error) {
	if len(p.autoReady) == 0 {
		return nil, nil
	}
	taken := map[string]bool{}
	rows, err := tx.Query(ctx, `SELECT provider, provider_id FROM submissions WHERE round_id = ?`, r.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var prov, pid string
		if err := rows.Scan(&prov, &pid); err != nil {
			rows.Close()
			return nil, err
		}
		taken[prov+":"+pid] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var events []event
	for _, uid := range p.autoReady {
		need := l.SubmissionsPerUser - p.submitted[uid]
		drafts, err := listDrafts(ctx, tx, r.ID, uid)
		if err != nil {
			return nil, err
		}
		var picks []Draft
		var clash *Draft
		mine := map[string]bool{}
		for i := range drafts {
			d := &drafts[i]
			if !d.Complete() || len(picks) == need {
				continue
			}
			key := d.Track.Provider + ":" + d.Track.ProviderID
			if taken[key] || mine[key] {
				clash = d
				break
			}
			mine[key] = true
			picks = append(picks, *d)
		}
		label := fmt.Sprintf("%s · %s", l.Name, r.Title)
		if clash != nil || len(picks) < need {
			body := "Your drafts didn't cover every song this round, so nothing was submitted."
			if clash != nil {
				body = fmt.Sprintf("%q was already submitted, so none of your drafts were submitted.", clash.submittable().Title)
			}
			events = append(events, event{[]int64{uid}, notify.Message{Title: label + ": auto-submit didn't go through", Body: body, Link: roundLink(r.ID)}})
			continue
		}
		for _, d := range picks {
			if _, err := s.insertSubmission(ctx, tx, l, r.ID, uid, d.submittable(), d.Note); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM submission_drafts WHERE id = ?`, d.ID); err != nil {
				return nil, err
			}
			taken[d.Track.Provider+":"+d.Track.ProviderID] = true
			p.submitted[uid]++
		}
		events = append(events, event{[]int64{uid}, notify.Message{
			Title: label + ": your drafts were submitted",
			Body:  fmt.Sprintf("Auto-submit entered %d of your drafts.", len(picks)),
			Link:  roundLink(r.ID),
		}})
	}
	return events, nil
}
