// Package leagues implements music leagues: membership, rounds and their
// schedule, submissions, voting, comments, scoring and player statistics.
package leagues

import (
	"database/sql"
)

// League statuses.
const (
	LeagueDraft    = "draft"
	LeagueActive   = "active"
	LeagueFinished = "finished"
)

// Round statuses, in lifecycle order.
const (
	RoundUpcoming   = "upcoming"
	RoundSubmitting = "submitting"
	RoundVoting     = "voting"
	RoundFinished   = "finished"
)

// Member roles.
const (
	RoleOwner  = "owner"
	RoleCohost = "cohost"
	RoleMember = "member"
)

// Comment visibilities.
const (
	VisibleImmediately = "immediate"
	VisibleAtResults   = "results"
)

// Actor is the user performing an action.
type Actor struct {
	ID    int64
	Admin bool
}

// League is a league and its rules.
type League struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	Description        string `json:"description"`
	CreatedBy          *int64 `json:"createdBy"`
	IsPublic           bool   `json:"isPublic"`
	Status             string `json:"status"`
	Indefinite         bool   `json:"indefinite"`
	SubmissionsPerUser int    `json:"submissionsPerUser"`
	PointsPerVoter     int    `json:"pointsPerVoter"`
	MaxPointsPerSong   int    `json:"maxPointsPerSong"`
	SubmissionSecs     int64  `json:"submissionSecs"`
	VotingSecs         int64  `json:"votingSecs"`
	GapSecs            int64  `json:"gapSecs"`
	Anonymous          bool   `json:"anonymous"`
	PenalizeNoVote     bool   `json:"penalizeNoVote"`
	EarlyAdvance       bool   `json:"earlyAdvance"`
	AcceptingRequests  bool   `json:"acceptingRequests"`
	// What visitors (non-members) can see in a public league.
	PublicMembers   bool   `json:"publicMembers"`
	PublicStandings bool   `json:"publicStandings"`
	PublicResults   bool   `json:"publicResults"`
	PublicComments  bool   `json:"publicComments"`
	StartedAt       *int64 `json:"startedAt"`
	FinishedAt      *int64 `json:"finishedAt"`
	CreatedAt       int64  `json:"createdAt"`

	MemberCount int    `json:"memberCount"`
	OwnerName   string `json:"ownerName"`
}

// Round is one themed round of a league.
type Round struct {
	ID               int64  `json:"id"`
	LeagueID         int64  `json:"leagueId"`
	Seq              int    `json:"seq"`
	Title            string `json:"title"`
	Description      string `json:"description"`
	Status           string `json:"status"`
	SubmissionSecs   int64  `json:"submissionSecs"`
	VotingSecs       int64  `json:"votingSecs"`
	OpensAt          *int64 `json:"opensAt"`
	SubmissionsDueAt *int64 `json:"submissionsDueAt"`
	VotesDueAt       *int64 `json:"votesDueAt"`
	RemindedSub      bool   `json:"-"`
	RemindedVote     bool   `json:"-"`
	ReadySub         bool   `json:"-"`
	ReadyVote        bool   `json:"-"`
	CreatedAt        int64  `json:"createdAt"`
}

// Active reports whether the round is accepting submissions or votes.
func (r *Round) Active() bool { return r.Status == RoundSubmitting || r.Status == RoundVoting }

// UserRef is a minimal public view of a user.
type UserRef struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
}

// Member is a league member.
type Member struct {
	UserRef
	Role     string `json:"role"`
	JoinedAt int64  `json:"joinedAt"`
}

// Submission is a song entered into a round. Clients only ever see its random
// Ref (as "id"), never the sequential database id or when it was submitted,
// so nothing about a song reveals who submitted it or when.
type Submission struct {
	ID         int64  `json:"-"`
	Ref        string `json:"id"`
	RoundID    int64  `json:"roundId"`
	UserID     int64  `json:"-"`
	Provider   string `json:"provider"`
	ProviderID string `json:"providerId"`
	URL        string `json:"url"`
	EmbedURL   string `json:"embedUrl"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	ArtworkURL string `json:"artworkUrl"`
	DurationMS int64  `json:"durationMs"`
	Note       string `json:"note"`
	Position   int    `json:"-"`
	CreatedAt  int64  `json:"-"`
}

// Comment is a remark on a submission.
type Comment struct {
	ID           int64    `json:"id"`
	SubmissionID int64    `json:"-"`
	UserID       int64    `json:"-"`
	Author       *UserRef `json:"author"` // nil while anonymous
	Mine         bool     `json:"mine"`
	Body         string   `json:"body"`
	Visibility   string   `json:"visibility"`
	CreatedAt    int64    `json:"createdAt"`
}

type rowScanner interface{ Scan(...any) error }

func nullInt(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}
