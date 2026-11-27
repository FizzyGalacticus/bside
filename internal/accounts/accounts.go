// Package accounts manages users, passwords and login sessions.
package accounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/store"
)

// SessionTTL is how long a login lasts.
const SessionTTL = 30 * 24 * time.Hour

const (
	settingSignupsOpen   = "signups_open"
	settingPasswordLogin = "password_login"
)

var usernameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{1,30}[a-z0-9]$`)

// User is the public representation of an account.
type User struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
	IsAdmin     bool   `json:"isAdmin"`
	Disabled    bool   `json:"disabled"`
	CreatedAt   int64  `json:"createdAt"`
	HasPassword bool   `json:"hasPassword"`
	AutoSubmit  bool   `json:"autoSubmit"`
	// Private users don't appear in user search; hosts can still invite them
	// by exact username.
	Private bool `json:"private"`
}

// Service implements account operations.
type Service struct {
	db  *store.DB
	now func() time.Time
}

// NewService builds an account service.
func NewService(db *store.DB) *Service {
	return &Service{db: db, now: time.Now}
}

const userCols = `id, username, display_name, is_admin, disabled, created_at, password_hash <> '', auto_submit, is_private`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.IsAdmin, &u.Disabled, &u.CreatedAt, &u.HasPassword, &u.AutoSubmit, &u.Private)
	if err != nil {
		return nil, store.NotFound(err)
	}
	return &u, nil
}

// NormalizeUsername lowercases and trims a username.
func NormalizeUsername(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func validateUsername(username string) error {
	if !usernameRE.MatchString(username) {
		return apperr.BadRequest("usernames are 3-32 characters: letters, numbers, '.', '_' or '-'")
	}
	return nil
}

func validatePassword(pw string) error {
	if utf8.RuneCountInString(pw) < 8 {
		return apperr.BadRequest("passwords must be at least 8 characters")
	}
	if len(pw) > 72 {
		return apperr.BadRequest("passwords must be at most 72 bytes")
	}
	return nil
}

func cleanDisplayName(name, fallback string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = fallback
	}
	if utf8.RuneCountInString(name) > 64 {
		return "", apperr.BadRequest("display names are at most 64 characters")
	}
	return name, nil
}

// dummyHash is compared against when a username doesn't exist.
var dummyHash = sync.OnceValue(func() []byte {
	b, _ := bcrypt.GenerateFromPassword([]byte("not-a-real-password"), bcrypt.DefaultCost)
	return b
})

func hashPassword(pw string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	return string(b), err
}

// SignupsOpen reports whether new accounts may register.
func (s *Service) SignupsOpen(ctx context.Context) bool {
	v, err := s.db.GetSetting(ctx, settingSignupsOpen)
	return err != nil || v != "false"
}

// PasswordLoginAllowed reports whether non-superusers may sign in (or sign
// up) with a password. When off, they must use a sign-in provider.
func (s *Service) PasswordLoginAllowed(ctx context.Context) bool {
	v, err := s.db.GetSetting(ctx, settingPasswordLogin)
	return err != nil || v != "false"
}

// SetPasswordLoginAllowed toggles password sign-in for non-superusers.
func (s *Service) SetPasswordLoginAllowed(ctx context.Context, on bool) error {
	return s.db.SetSetting(ctx, settingPasswordLogin, strconv.FormatBool(on))
}

// SetSignupsOpen toggles self-registration.
func (s *Service) SetSignupsOpen(ctx context.Context, open bool) error {
	v := "true"
	if !open {
		v = "false"
	}
	return s.db.SetSetting(ctx, settingSignupsOpen, v)
}

func (s *Service) userCount(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// FirstRun reports whether no accounts exist yet.
func (s *Service) FirstRun(ctx context.Context) bool {
	n, err := s.userCount(ctx)
	return err == nil && n == 0
}

// Register creates an account. The first account ever created becomes the
// superuser, and registration is always allowed for it.
func (s *Service) Register(ctx context.Context, username, displayName, password string) (*User, error) {
	count, err := s.userCount(ctx)
	if err != nil {
		return nil, err
	}
	if count > 0 && !s.SignupsOpen(ctx) {
		return nil, apperr.Forbidden("sign-ups are currently closed")
	}
	if count > 0 && !s.PasswordLoginAllowed(ctx) {
		return nil, apperr.Forbidden("password sign-ups are turned off; use one of the sign-in buttons")
	}
	return s.Create(ctx, username, displayName, password, count == 0)
}

// Create inserts an account without checking sign-up policy.
func (s *Service) Create(ctx context.Context, username, displayName, password string, admin bool) (*User, error) {
	username = NormalizeUsername(username)
	if err := validateUsername(username); err != nil {
		return nil, err
	}
	if err := validatePassword(password); err != nil {
		return nil, err
	}
	displayName, err := cleanDisplayName(displayName, username)
	if err != nil {
		return nil, err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return nil, err
	}
	id, err := s.db.Insert(ctx,
		`INSERT INTO users (username, display_name, password_hash, is_admin, disabled, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		username, displayName, hash, admin, false, s.now().Unix())
	if store.IsUniqueViolation(err) {
		return nil, apperr.Conflict("that username is taken")
	}
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// EnsureSuperuser creates the account if missing, otherwise promotes it and
// resets its password. Used for bootstrapping from the environment.
func (s *Service) EnsureSuperuser(ctx context.Context, username, password string) error {
	u, err := s.GetByUsername(ctx, username)
	if errors.Is(err, store.ErrNotFound) {
		_, err = s.Create(ctx, username, "", password, true)
		return err
	}
	if err != nil {
		return err
	}
	if err := s.SetPassword(ctx, u.ID, password); err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE users SET is_admin = ?, disabled = ? WHERE id = ?`, true, false, u.ID)
	return err
}

// Authenticate verifies credentials.
func (s *Service) Authenticate(ctx context.Context, username, password string) (*User, error) {
	var id int64
	var hash string
	var disabled, admin bool
	err := s.db.QueryRow(ctx, `SELECT id, password_hash, disabled, is_admin FROM users WHERE username = ?`,
		NormalizeUsername(username)).Scan(&id, &hash, &disabled, &admin)
	if err != nil || hash == "" {
		// Burn comparable time so usernames can't be probed by timing.
		_ = bcrypt.CompareHashAndPassword(dummyHash(), []byte(password))
		return nil, apperr.Unauthorized("invalid username or password")
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return nil, apperr.Unauthorized("invalid username or password")
	}
	if disabled {
		return nil, apperr.Forbidden("this account has been disabled")
	}
	// Superusers can always use their password so they can't be locked out.
	if !admin && !s.PasswordLoginAllowed(ctx) {
		return nil, apperr.Forbidden("password sign-in is turned off; use one of the sign-in buttons")
	}
	return s.Get(ctx, id)
}

// Get loads a user by id.
func (s *Service) Get(ctx context.Context, id int64) (*User, error) {
	return scanUser(s.db.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

// GetByUsername loads a user by username.
func (s *Service) GetByUsername(ctx context.Context, username string) (*User, error) {
	return scanUser(s.db.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE username = ?`, NormalizeUsername(username)))
}

// Search finds users whose username or display name contains q.
func (s *Service) Search(ctx context.Context, q string, limit, offset int, opts SearchOptions) ([]User, error) {
	like := "%" + escapeLike(strings.ToLower(strings.TrimSpace(q))) + "%"
	query := `SELECT ` + userCols + ` FROM users WHERE (username LIKE ? OR LOWER(display_name) LIKE ?)`
	if !opts.IncludeDisabled {
		query += ` AND disabled = FALSE`
	}
	if !opts.IncludePrivate {
		query += ` AND is_private = FALSE`
	}
	query += ` ORDER BY username LIMIT ? OFFSET ?`
	rows, err := s.db.Query(ctx, query, like, like, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

func escapeLike(s string) string {
	return strings.NewReplacer(`%`, ``, `_`, ``).Replace(s)
}

// SearchOptions controls which accounts Search returns.
type SearchOptions struct {
	IncludeDisabled bool
	IncludePrivate  bool
}

// SetPrivate hides (or shows) the user in user search.
func (s *Service) SetPrivate(ctx context.Context, id int64, private bool) error {
	_, err := s.db.Exec(ctx, `UPDATE users SET is_private = ? WHERE id = ?`, private, id)
	return err
}

// UpdateProfile changes a user's display name.
func (s *Service) UpdateProfile(ctx context.Context, id int64, displayName string) (*User, error) {
	u, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	name, err := cleanDisplayName(displayName, u.Username)
	if err != nil {
		return nil, err
	}
	if _, err := s.db.Exec(ctx, `UPDATE users SET display_name = ? WHERE id = ?`, name, id); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// SetAutoSubmit turns automatic submission of drafts on or off.
func (s *Service) SetAutoSubmit(ctx context.Context, id int64, on bool) error {
	_, err := s.db.Exec(ctx, `UPDATE users SET auto_submit = ? WHERE id = ?`, on, id)
	return err
}

// ChangePassword verifies the old password and sets a new one. Accounts
// created through a sign-in provider have no password yet and can set one
// without the old one.
func (s *Service) ChangePassword(ctx context.Context, id int64, oldPw, newPw string) error {
	var hash string
	if err := s.db.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = ?`, id).Scan(&hash); err != nil {
		return store.NotFound(err)
	}
	if hash != "" && bcrypt.CompareHashAndPassword([]byte(hash), []byte(oldPw)) != nil {
		return apperr.BadRequest("current password is incorrect")
	}
	return s.SetPassword(ctx, id, newPw)
}

// SetPassword replaces a password without verification (admin reset).
func (s *Service) SetPassword(ctx context.Context, id int64, pw string) error {
	if err := validatePassword(pw); err != nil {
		return err
	}
	hash, err := hashPassword(pw)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, id)
	return err
}

// AdminUpdate is the set of fields a superuser may change.
type AdminUpdate struct {
	DisplayName *string `json:"displayName"`
	IsAdmin     *bool   `json:"isAdmin"`
	Disabled    *bool   `json:"disabled"`
	Password    *string `json:"password"`
}

// AdminEdit applies a superuser's changes to an account.
func (s *Service) AdminEdit(ctx context.Context, actorID, id int64, upd AdminUpdate) (*User, error) {
	u, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if id == actorID && ((upd.IsAdmin != nil && !*upd.IsAdmin) || (upd.Disabled != nil && *upd.Disabled)) {
		return nil, apperr.BadRequest("you can't demote or disable your own account")
	}
	if upd.DisplayName != nil {
		if _, err := s.UpdateProfile(ctx, id, *upd.DisplayName); err != nil {
			return nil, err
		}
	}
	if upd.Password != nil {
		if err := s.SetPassword(ctx, id, *upd.Password); err != nil {
			return nil, err
		}
		if err := s.RevokeSessions(ctx, id); err != nil {
			return nil, err
		}
	}
	if upd.IsAdmin != nil {
		u.IsAdmin = *upd.IsAdmin
	}
	if upd.Disabled != nil {
		u.Disabled = *upd.Disabled
	}
	if _, err := s.db.Exec(ctx, `UPDATE users SET is_admin = ?, disabled = ? WHERE id = ?`, u.IsAdmin, u.Disabled, id); err != nil {
		return nil, err
	}
	if u.Disabled {
		if err := s.RevokeSessions(ctx, id); err != nil {
			return nil, err
		}
	}
	return s.Get(ctx, id)
}

// Delete removes an account and everything it owns.
func (s *Service) Delete(ctx context.Context, id int64) error {
	_, err := s.db.Exec(ctx, `DELETE FROM users WHERE id = ?`, id)
	return err
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CreateSession issues a new login token for the user.
func (s *Service) CreateSession(ctx context.Context, userID int64) (string, time.Time, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", time.Time{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(buf)
	now := s.now()
	expires := now.Add(SessionTTL)
	_, err := s.db.Exec(ctx, `INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		hashToken(token), userID, now.Unix(), expires.Unix())
	return token, expires, err
}

// SessionUser resolves a session token into its (enabled) user.
func (s *Service) SessionUser(ctx context.Context, token string) (*User, error) {
	if token == "" {
		return nil, store.ErrNotFound
	}
	row := s.db.QueryRow(ctx, `SELECT u.id, u.username, u.display_name, u.is_admin, u.disabled, u.created_at,
		u.password_hash <> '', u.auto_submit, u.is_private FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ? AND u.disabled = FALSE`, hashToken(token), s.now().Unix())
	return scanUser(row)
}

// DeleteSession logs a token out.
func (s *Service) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashToken(token))
	return err
}

// RevokeSessions logs a user out everywhere.
func (s *Service) RevokeSessions(ctx context.Context, userID int64) error {
	_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
	return err
}

// PurgeExpiredSessions removes stale session rows.
func (s *Service) PurgeExpiredSessions(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, s.now().Unix())
	return err
}
