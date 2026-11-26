package accounts

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/store"
)

// ExternalLogin is an identity asserted by a sign-in provider.
type ExternalLogin struct {
	Provider string
	Subject  string
	Email    string
	Name     string
}

// LinkedLogin is a sign-in provider connected to an account.
type LinkedLogin struct {
	ID          int64  `json:"id"`
	Provider    string `json:"provider"`
	Email       string `json:"email"`
	Name        string `json:"name"`
	CreatedAt   int64  `json:"createdAt"`
	LastLoginAt int64  `json:"lastLoginAt"`
}

func clip(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

// UserByLogin finds the account linked to a provider identity and records
// the sign-in. It returns store.ErrNotFound when nothing is linked.
func (s *Service) UserByLogin(ctx context.Context, ext ExternalLogin) (*User, error) {
	var userID int64
	err := s.db.QueryRow(ctx, `SELECT user_id FROM user_identities WHERE provider = ? AND subject = ?`,
		ext.Provider, ext.Subject).Scan(&userID)
	if err != nil {
		return nil, store.NotFound(err)
	}
	if _, err := s.db.Exec(ctx, `UPDATE user_identities SET email = ?, name = ?, last_login_at = ? WHERE provider = ? AND subject = ?`,
		clip(ext.Email, 320), clip(ext.Name, 255), s.now().Unix(), ext.Provider, ext.Subject); err != nil {
		return nil, err
	}
	u, err := s.Get(ctx, userID)
	if err != nil {
		return nil, err
	}
	if u.Disabled {
		return nil, apperr.Forbidden("this account has been disabled")
	}
	return u, nil
}

func (s *Service) insertLogin(ctx context.Context, q store.Querier, userID int64, ext ExternalLogin) error {
	now := s.now().Unix()
	_, err := q.Exec(ctx, `INSERT INTO user_identities (user_id, provider, subject, email, name, created_at, last_login_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, userID, ext.Provider, ext.Subject, clip(ext.Email, 320), clip(ext.Name, 255), now, now)
	return err
}

// Link connects a provider identity to an existing account.
func (s *Service) Link(ctx context.Context, userID int64, ext ExternalLogin) error {
	var owner int64
	err := s.db.QueryRow(ctx, `SELECT user_id FROM user_identities WHERE provider = ? AND subject = ?`,
		ext.Provider, ext.Subject).Scan(&owner)
	switch {
	case err == nil && owner == userID:
		return nil
	case err == nil:
		return apperr.Conflict("that account is already connected to a different B-Side user")
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	var already int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM user_identities WHERE user_id = ? AND provider = ?`,
		userID, ext.Provider).Scan(&already); err != nil {
		return err
	}
	if already > 0 {
		return apperr.Conflict("you already have an account from this provider connected; disconnect it first")
	}
	return s.insertLogin(ctx, s.db, userID, ext)
}

// RegisterWithLogin creates a password-less account for a provider
// identity, following the same sign-up policy as Register.
func (s *Service) RegisterWithLogin(ctx context.Context, username, displayName string, ext ExternalLogin) (*User, error) {
	count, err := s.userCount(ctx)
	if err != nil {
		return nil, err
	}
	if count > 0 && !s.SignupsOpen(ctx) {
		return nil, apperr.Forbidden("sign-ups are currently closed")
	}
	username = NormalizeUsername(username)
	if err := validateUsername(username); err != nil {
		return nil, err
	}
	displayName, err = cleanDisplayName(displayName, username)
	if err != nil {
		return nil, err
	}
	var id int64
	err = s.db.InTx(ctx, func(tx store.Querier) error {
		var err error
		id, err = tx.Insert(ctx,
			`INSERT INTO users (username, display_name, password_hash, is_admin, disabled, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			username, displayName, "", count == 0, false, s.now().Unix())
		if store.IsUniqueViolation(err) {
			return apperr.Conflict("that username is taken")
		}
		if err != nil {
			return err
		}
		err = s.insertLogin(ctx, tx, id, ext)
		if store.IsUniqueViolation(err) {
			return apperr.Conflict("that account is already connected to a B-Side user; sign in instead")
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// Logins lists the providers connected to an account.
func (s *Service) Logins(ctx context.Context, userID int64) ([]LinkedLogin, error) {
	rows, err := s.db.Query(ctx, `SELECT id, provider, email, name, created_at, last_login_at
		FROM user_identities WHERE user_id = ? ORDER BY created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LinkedLogin{}
	for rows.Next() {
		var l LinkedLogin
		if err := rows.Scan(&l.ID, &l.Provider, &l.Email, &l.Name, &l.CreatedAt, &l.LastLoginAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// Unlink disconnects a provider. Users can't remove their last way to sign
// in; force (superuser) skips that check.
func (s *Service) Unlink(ctx context.Context, userID, loginID int64, force bool) error {
	return s.db.InTx(ctx, func(tx store.Querier) error {
		var owner int64
		err := tx.QueryRow(ctx, `SELECT user_id FROM user_identities WHERE id = ?`, loginID).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && owner != userID) {
			return apperr.NotFound("that connected account doesn't exist")
		}
		if err != nil {
			return err
		}
		if !force {
			var logins int
			var hash string
			if err := tx.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM user_identities WHERE user_id = ?), password_hash FROM users WHERE id = ?`,
				userID, userID).Scan(&logins, &hash); err != nil {
				return err
			}
			if logins <= 1 && hash == "" {
				return apperr.Conflict("this is your only way to sign in; set a password or connect another account first")
			}
		}
		_, err = tx.Exec(ctx, `DELETE FROM user_identities WHERE id = ?`, loginID)
		return err
	})
}

var usernameJunk = regexp.MustCompile(`[^a-z0-9_.-]+`)

// SuggestUsername turns a provider handle into an available username.
func (s *Service) SuggestUsername(ctx context.Context, hints ...string) string {
	base := ""
	for _, h := range hints {
		h = strings.Trim(usernameJunk.ReplaceAllString(strings.ToLower(h), ""), "_.-")
		if len(h) >= 3 {
			base = h
			break
		}
	}
	if base == "" {
		base = "player"
	}
	if len(base) > 28 {
		base = strings.Trim(base[:28], "_.-")
	}
	candidate := base
	for i := 2; i < 1000; i++ {
		if validateUsername(candidate) == nil {
			if _, err := s.GetByUsername(ctx, candidate); errors.Is(err, store.ErrNotFound) {
				return candidate
			}
		}
		candidate = base + strconv.Itoa(i)
	}
	return ""
}
