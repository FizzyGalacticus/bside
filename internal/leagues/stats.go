package leagues

import (
	"context"
	"errors"
	"sort"

	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/store"
)

// Podium counts 1st, 2nd and 3rd place finishes.
type Podium struct {
	First  int `json:"first"`
	Second int `json:"second"`
	Third  int `json:"third"`
}

func (p *Podium) add(rank, points int) {
	if points <= 0 {
		return
	}
	switch rank {
	case 1:
		p.First++
	case 2:
		p.Second++
	case 3:
		p.Third++
	}
}

// SongStat is one submission's result.
type SongStat struct {
	SubmissionID int64  `json:"-"`
	Title        string `json:"title"`
	Artist       string `json:"artist"`
	Provider     string `json:"provider"`
	URL          string `json:"url"`
	ArtworkURL   string `json:"artworkUrl"`
	Points       int    `json:"points"`
	Voters       int    `json:"voters"`
	Rank         int    `json:"rank"`
	Penalized    bool   `json:"penalized"`
	RoundID      int64  `json:"roundId"`
	RoundTitle   string `json:"roundTitle"`
	LeagueName   string `json:"leagueName"`
}

// RoundStat is a player's result in one round.
type RoundStat struct {
	RoundID int64      `json:"roundId"`
	Title   string     `json:"title"`
	Points  int        `json:"points"`
	Rank    int        `json:"rank"`
	Of      int        `json:"of"`
	Songs   []SongStat `json:"songs"`
}

// LeagueStat is a player's result in one league.
type LeagueStat struct {
	League       IDName      `json:"league"`
	Status       string      `json:"status"`
	Points       int         `json:"points"`
	Rank         int         `json:"rank"`
	Of           int         `json:"of"`
	RoundsPlayed int         `json:"roundsPlayed"`
	Rounds       []RoundStat `json:"rounds"`
}

// FanStat is someone who gave the player points.
type FanStat struct {
	User   UserRef `json:"user"`
	Points int     `json:"points"`
}

// Stats are a player's lifetime statistics.
type Stats struct {
	User             UserRef      `json:"user"`
	MemberSince      int64        `json:"memberSince"`
	Leagues          int          `json:"leagues"`
	LeaguesFinished  int          `json:"leaguesFinished"`
	Rounds           int          `json:"rounds"`
	Submissions      int          `json:"submissions"`
	TotalPoints      int          `json:"totalPoints"`
	VotesReceived    int          `json:"votesReceived"`
	AvgPoints        float64      `json:"avgPoints"`
	RoundPodiums     Podium       `json:"roundPodiums"`
	LeaguePodiums    Podium       `json:"leaguePodiums"`
	BestSong         *SongStat    `json:"bestSong"`
	TopFans          []FanStat    `json:"topFans"`
	PerLeague        []LeagueStat `json:"perLeague"`
	HiddenLeagueNote bool         `json:"hiddenLeagues"`
}

// UserStats computes lifetime statistics for a user. Only finished rounds
// count, so nothing leaks while a round is anonymous. Private leagues the
// viewer can't see are included in totals but not itemized.
func (s *Service) UserStats(ctx context.Context, actor Actor, userID int64) (*Stats, error) {
	ref, err := s.userRef(ctx, userID)
	if err != nil {
		return nil, err
	}
	st := &Stats{User: ref, TopFans: []FanStat{}, PerLeague: []LeagueStat{}}
	if err := s.db.QueryRow(ctx, `SELECT created_at FROM users WHERE id = ?`, userID).Scan(&st.MemberSince); err != nil {
		return nil, err
	}
	leagueIDs, err := queryIDs(ctx, s.db, `SELECT league_id FROM league_members WHERE user_id = ?
		UNION SELECT r.league_id FROM submissions sub JOIN rounds r ON r.id = sub.round_id WHERE sub.user_id = ?`, userID, userID)
	if err != nil {
		return nil, err
	}
	songs, err := s.userSongs(ctx, userID)
	if err != nil {
		return nil, err
	}
	for _, lid := range leagueIDs {
		l, err := getLeague(ctx, s.db, lid)
		if err != nil {
			return nil, err
		}
		ls, err := s.leagueStat(ctx, l, userID, songs, st)
		if err != nil {
			return nil, err
		}
		st.Leagues++
		if l.Status == LeagueFinished {
			st.LeaguesFinished++
			st.LeaguePodiums.add(ls.Rank, ls.Points)
		}
		if s.canSeeLeague(ctx, actor, l) || actor.ID == userID {
			st.PerLeague = append(st.PerLeague, ls)
		} else {
			st.HiddenLeagueNote = true
		}
	}
	if st.Submissions > 0 {
		st.AvgPoints = float64(st.TotalPoints) / float64(st.Submissions)
	}
	if st.TopFans, err = s.topFans(ctx, userID, 5); err != nil {
		return nil, err
	}
	return st, nil
}

func (s *Service) canSeeLeague(ctx context.Context, actor Actor, l *League) bool {
	if actor.Admin {
		return true
	}
	role, err := memberRole(ctx, s.db, l.ID, actor.ID)
	if err == nil && role != "" {
		return true
	}
	// Visitors only see a public league's results if the hosts allow it.
	return l.IsPublic && l.PublicResults
}

// leagueStat scores one league and folds the user's results into st.
func (s *Service) leagueStat(ctx context.Context, l *League, userID int64, songs map[int64]SongStat, st *Stats) (LeagueStat, error) {
	ls := LeagueStat{League: IDName{ID: l.ID, Name: l.Name}, Status: l.Status, Rounds: []RoundStat{}}
	res, err := s.leagueResults(ctx, l)
	if err != nil {
		return ls, err
	}
	ls.Of = len(res.Standings)
	for _, standing := range res.Standings {
		if standing.User.ID == userID {
			ls.Points, ls.Rank, ls.RoundsPlayed = standing.Points, standing.Rank, standing.RoundsPlayed
		}
	}
	for _, rr := range res.Rounds {
		rs := RoundStat{RoundID: rr.Round.ID, Title: rr.Round.Title, Of: len(rr.Users), Songs: []SongStat{}}
		played := false
		for _, u := range rr.Users {
			if u.UserID == userID {
				rs.Points, rs.Rank, played = u.Points, u.Rank, true
			}
		}
		if !played {
			continue
		}
		st.Rounds++
		st.RoundPodiums.add(rs.Rank, rs.Points)
		for _, sc := range rr.Subs {
			if sc.UserID != userID {
				continue
			}
			song := songs[sc.SubmissionID]
			song.Points, song.Voters, song.Rank, song.Penalized = sc.Points, sc.Voters, sc.Rank, sc.Penalized
			song.RoundID, song.RoundTitle, song.LeagueName = rr.Round.ID, rr.Round.Title, l.Name
			rs.Songs = append(rs.Songs, song)
			st.Submissions++
			st.TotalPoints += sc.Points
			st.VotesReceived += sc.Voters
			if st.BestSong == nil || song.Points > st.BestSong.Points {
				st.BestSong = &song
			}
		}
		ls.Rounds = append(ls.Rounds, rs)
	}
	return ls, nil
}

func (s *Service) userSongs(ctx context.Context, userID int64) (map[int64]SongStat, error) {
	rows, err := s.db.Query(ctx, `SELECT id, title, artist, provider, url, artwork_url FROM submissions WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]SongStat{}
	for rows.Next() {
		var ss SongStat
		if err := rows.Scan(&ss.SubmissionID, &ss.Title, &ss.Artist, &ss.Provider, &ss.URL, &ss.ArtworkURL); err != nil {
			return nil, err
		}
		out[ss.SubmissionID] = ss
	}
	return out, rows.Err()
}

func (s *Service) topFans(ctx context.Context, userID int64, limit int) ([]FanStat, error) {
	totals, err := countsByUser(ctx, s.db, `SELECT v.voter_id, SUM(v.points) FROM votes v
		JOIN submissions sub ON sub.id = v.submission_id
		JOIN rounds r ON r.id = v.round_id
		WHERE sub.user_id = ? AND r.status = ? GROUP BY v.voter_id`, userID, RoundFinished)
	if err != nil {
		return nil, err
	}
	fans := []FanStat{}
	for uid, pts := range totals {
		ref, err := s.userRef(ctx, uid)
		if err != nil {
			continue
		}
		fans = append(fans, FanStat{User: ref, Points: pts})
	}
	sort.Slice(fans, func(i, j int) bool {
		if fans[i].Points != fans[j].Points {
			return fans[i].Points > fans[j].Points
		}
		return fans[i].User.Username < fans[j].User.Username
	})
	if len(fans) > limit {
		fans = fans[:limit]
	}
	return fans, nil
}

// UserIDByUsername resolves a username for profile lookups.
func (s *Service) UserIDByUsername(ctx context.Context, username string) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, `SELECT id FROM users WHERE username = ?`, username).Scan(&id)
	if errors.Is(store.NotFound(err), store.ErrNotFound) {
		return 0, apperr.NotFound("user not found")
	}
	return id, err
}
