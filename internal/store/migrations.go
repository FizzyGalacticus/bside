package store

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"fmt"
	"strings"
	"time"
)

// Migrations are applied in order and tracked in schema_migrations. Each
// migration is a list of statements written in a neutral dialect with these
// tokens substituted per database:
//
//	{{ID}}   auto-incrementing 64-bit primary key column definition
//	{{TEXT}} unbounded text column type
//	{{OPTS}} trailing CREATE TABLE options (charset/engine on MySQL)
//
// Never edit a migration that has shipped; append a new one instead.
var migrations = [][]string{
	// 1: schema
	{
		// ---- accounts ----
		`CREATE TABLE users (
			id {{ID}},
			username VARCHAR(64) NOT NULL,
			display_name VARCHAR(255) NOT NULL,
			password_hash VARCHAR(255) NOT NULL, -- empty for provider-only accounts
			is_admin BOOLEAN NOT NULL DEFAULT FALSE,
			disabled BOOLEAN NOT NULL DEFAULT FALSE,
			auto_submit BOOLEAN NOT NULL DEFAULT FALSE, -- submit song drafts when submissions close
			is_private BOOLEAN NOT NULL DEFAULT FALSE, -- hidden from player search
			created_at BIGINT NOT NULL,
			UNIQUE (username)
		){{OPTS}}`,
		`CREATE TABLE sessions (
			token_hash VARCHAR(64) NOT NULL PRIMARY KEY,
			user_id BIGINT NOT NULL,
			created_at BIGINT NOT NULL,
			expires_at BIGINT NOT NULL,
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
		){{OPTS}}`,
		`CREATE INDEX idx_sessions_user ON sessions(user_id)`,
		// logins linked from sign-in providers (Google, Discord, OIDC)
		`CREATE TABLE user_identities (
			id {{ID}},
			user_id BIGINT NOT NULL,
			provider VARCHAR(32) NOT NULL,
			subject VARCHAR(255) NOT NULL,
			email VARCHAR(320) NOT NULL,
			name VARCHAR(255) NOT NULL,
			created_at BIGINT NOT NULL,
			last_login_at BIGINT NOT NULL,
			UNIQUE (provider, subject),
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
		){{OPTS}}`,
		`CREATE INDEX idx_identities_user ON user_identities(user_id)`,
		`CREATE TABLE settings (
			name VARCHAR(64) NOT NULL PRIMARY KEY,
			value {{TEXT}} NOT NULL
		){{OPTS}}`,

		// ---- leagues and membership ----
		`CREATE TABLE leagues (
			id {{ID}},
			name VARCHAR(255) NOT NULL,
			description {{TEXT}} NOT NULL,
			created_by BIGINT NULL,
			is_public BOOLEAN NOT NULL DEFAULT FALSE,
			status VARCHAR(16) NOT NULL,
			indefinite BOOLEAN NOT NULL DEFAULT FALSE,
			submissions_per_user INTEGER NOT NULL,
			points_per_voter INTEGER NOT NULL,
			max_points_per_song INTEGER NOT NULL,
			submission_secs BIGINT NOT NULL,
			voting_secs BIGINT NOT NULL,
			gap_secs BIGINT NOT NULL,
			anonymous BOOLEAN NOT NULL DEFAULT TRUE,
			penalize_no_vote BOOLEAN NOT NULL DEFAULT TRUE,
			early_advance BOOLEAN NOT NULL DEFAULT TRUE,
			accepting_requests BOOLEAN NOT NULL DEFAULT TRUE,
			-- what visitors (non-members) of a public league can see
			public_members BOOLEAN NOT NULL DEFAULT TRUE,
			public_standings BOOLEAN NOT NULL DEFAULT TRUE,
			public_results BOOLEAN NOT NULL DEFAULT TRUE,
			public_comments BOOLEAN NOT NULL DEFAULT FALSE,
			started_at BIGINT NULL,
			finished_at BIGINT NULL,
			created_at BIGINT NOT NULL,
			FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL
		){{OPTS}}`,
		`CREATE INDEX idx_leagues_public ON leagues(is_public)`,
		`CREATE TABLE league_members (
			league_id BIGINT NOT NULL,
			user_id BIGINT NOT NULL,
			role VARCHAR(16) NOT NULL,
			joined_at BIGINT NOT NULL,
			PRIMARY KEY (league_id, user_id),
			FOREIGN KEY (league_id) REFERENCES leagues(id) ON DELETE CASCADE,
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
		){{OPTS}}`,
		`CREATE INDEX idx_members_user ON league_members(user_id)`,
		`CREATE TABLE join_requests (
			id {{ID}},
			league_id BIGINT NOT NULL,
			user_id BIGINT NOT NULL,
			message {{TEXT}} NOT NULL,
			created_at BIGINT NOT NULL,
			UNIQUE (league_id, user_id),
			FOREIGN KEY (league_id) REFERENCES leagues(id) ON DELETE CASCADE,
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
		){{OPTS}}`,
		`CREATE TABLE invites (
			id {{ID}},
			league_id BIGINT NOT NULL,
			user_id BIGINT NOT NULL,
			invited_by BIGINT NULL,
			created_at BIGINT NOT NULL,
			UNIQUE (league_id, user_id),
			FOREIGN KEY (league_id) REFERENCES leagues(id) ON DELETE CASCADE,
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
			FOREIGN KEY (invited_by) REFERENCES users(id) ON DELETE SET NULL
		){{OPTS}}`,
		`CREATE INDEX idx_invites_user ON invites(user_id)`,

		// ---- rounds ----
		`CREATE TABLE rounds (
			id {{ID}},
			league_id BIGINT NOT NULL,
			seq INTEGER NOT NULL,
			title VARCHAR(255) NOT NULL,
			description {{TEXT}} NOT NULL,
			status VARCHAR(16) NOT NULL,
			submission_secs BIGINT NOT NULL,
			voting_secs BIGINT NOT NULL,
			opens_at BIGINT NULL,
			submissions_due_at BIGINT NULL,
			votes_due_at BIGINT NULL,
			reminded_sub BOOLEAN NOT NULL DEFAULT FALSE,
			reminded_vote BOOLEAN NOT NULL DEFAULT FALSE,
			-- hosts are told once when everyone is in, if early advance is off
			ready_sub_notified BOOLEAN NOT NULL DEFAULT FALSE,
			ready_vote_notified BOOLEAN NOT NULL DEFAULT FALSE,
			created_at BIGINT NOT NULL,
			FOREIGN KEY (league_id) REFERENCES leagues(id) ON DELETE CASCADE
		){{OPTS}}`,
		`CREATE INDEX idx_rounds_league ON rounds(league_id, seq)`,
		`CREATE INDEX idx_rounds_status ON rounds(status)`,
		// players sitting a round out
		`CREATE TABLE round_skips (
			round_id BIGINT NOT NULL,
			user_id BIGINT NOT NULL,
			created_at BIGINT NOT NULL,
			PRIMARY KEY (round_id, user_id),
			FOREIGN KEY (round_id) REFERENCES rounds(id) ON DELETE CASCADE,
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
		){{OPTS}}`,

		// ---- songs, drafts and votes ----
		// ref is the random public id; position is the playlist order shuffled
		// when voting opens. Neither reveals who submitted when.
		`CREATE TABLE submissions (
			id {{ID}},
			ref VARCHAR(32) NOT NULL,
			round_id BIGINT NOT NULL,
			user_id BIGINT NOT NULL,
			provider VARCHAR(32) NOT NULL,
			provider_id VARCHAR(255) NOT NULL,
			url {{TEXT}} NOT NULL,
			embed_url {{TEXT}} NOT NULL,
			title {{TEXT}} NOT NULL,
			artist {{TEXT}} NOT NULL,
			artwork_url {{TEXT}} NOT NULL,
			duration_ms BIGINT NOT NULL DEFAULT 0,
			note {{TEXT}} NOT NULL,
			position INTEGER NOT NULL DEFAULT 0,
			created_at BIGINT NOT NULL,
			UNIQUE (ref),
			UNIQUE (round_id, provider, provider_id),
			FOREIGN KEY (round_id) REFERENCES rounds(id) ON DELETE CASCADE,
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
		){{OPTS}}`,
		`CREATE INDEX idx_submissions_user ON submissions(user_id)`,
		// private, auto-saved song drafts; the resolved track is cached so
		// drafts can be submitted without another lookup
		`CREATE TABLE submission_drafts (
			id {{ID}},
			ref VARCHAR(32) NOT NULL,
			round_id BIGINT NOT NULL,
			user_id BIGINT NOT NULL,
			input_url {{TEXT}} NOT NULL,
			note {{TEXT}} NOT NULL,
			title_override {{TEXT}} NOT NULL,
			artist_override {{TEXT}} NOT NULL,
			provider VARCHAR(32) NOT NULL,
			provider_id VARCHAR(255) NOT NULL,
			url {{TEXT}} NOT NULL,
			embed_url {{TEXT}} NOT NULL,
			title {{TEXT}} NOT NULL,
			artist {{TEXT}} NOT NULL,
			artwork_url {{TEXT}} NOT NULL,
			duration_ms BIGINT NOT NULL DEFAULT 0,
			problem {{TEXT}} NOT NULL,
			position INTEGER NOT NULL,
			created_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL,
			UNIQUE (ref),
			FOREIGN KEY (round_id) REFERENCES rounds(id) ON DELETE CASCADE,
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
		){{OPTS}}`,
		`CREATE INDEX idx_drafts_round_user ON submission_drafts(round_id, user_id)`,
		`CREATE TABLE votes (
			round_id BIGINT NOT NULL,
			voter_id BIGINT NOT NULL,
			submission_id BIGINT NOT NULL,
			points INTEGER NOT NULL,
			created_at BIGINT NOT NULL,
			PRIMARY KEY (voter_id, submission_id),
			FOREIGN KEY (round_id) REFERENCES rounds(id) ON DELETE CASCADE,
			FOREIGN KEY (voter_id) REFERENCES users(id) ON DELETE CASCADE,
			FOREIGN KEY (submission_id) REFERENCES submissions(id) ON DELETE CASCADE
		){{OPTS}}`,
		`CREATE INDEX idx_votes_round ON votes(round_id)`,
		// auto-saved, unsubmitted ballots; published as-is when voting closes
		`CREATE TABLE vote_drafts (
			round_id BIGINT NOT NULL,
			voter_id BIGINT NOT NULL,
			submission_id BIGINT NOT NULL,
			points INTEGER NOT NULL,
			updated_at BIGINT NOT NULL,
			PRIMARY KEY (voter_id, submission_id),
			FOREIGN KEY (round_id) REFERENCES rounds(id) ON DELETE CASCADE,
			FOREIGN KEY (voter_id) REFERENCES users(id) ON DELETE CASCADE,
			FOREIGN KEY (submission_id) REFERENCES submissions(id) ON DELETE CASCADE
		){{OPTS}}`,
		`CREATE INDEX idx_vote_drafts_round ON vote_drafts(round_id)`,
		`CREATE TABLE comments (
			id {{ID}},
			submission_id BIGINT NOT NULL,
			user_id BIGINT NOT NULL,
			body {{TEXT}} NOT NULL,
			visibility VARCHAR(16) NOT NULL,
			created_at BIGINT NOT NULL,
			FOREIGN KEY (submission_id) REFERENCES submissions(id) ON DELETE CASCADE,
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
		){{OPTS}}`,
		`CREATE INDEX idx_comments_submission ON comments(submission_id)`,

		// ---- notifications ----
		`CREATE TABLE notifications (
			id {{ID}},
			user_id BIGINT NOT NULL,
			title VARCHAR(255) NOT NULL,
			body {{TEXT}} NOT NULL,
			link VARCHAR(512) NOT NULL,
			is_read BOOLEAN NOT NULL DEFAULT FALSE,
			created_at BIGINT NOT NULL,
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
		){{OPTS}}`,
		`CREATE INDEX idx_notifications_user ON notifications(user_id, created_at)`,
		`CREATE TABLE push_subscriptions (
			id {{ID}},
			user_id BIGINT NOT NULL,
			endpoint {{TEXT}} NOT NULL,
			p256dh VARCHAR(255) NOT NULL,
			auth VARCHAR(255) NOT NULL,
			created_at BIGINT NOT NULL,
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
		){{OPTS}}`,
		`CREATE INDEX idx_push_user ON push_subscriptions(user_id)`,
	},
}

// RandomRef returns an unguessable public identifier (80 random bits).
func RandomRef() string {
	b := make([]byte, 10)
	_, _ = rand.Read(b)
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}

func (db *DB) expand(stmt string) string {
	var id, text, opts string
	switch db.dialect {
	case Postgres:
		id, text = "BIGSERIAL PRIMARY KEY", "TEXT"
	case MySQL:
		id, text = "BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY", "LONGTEXT"
		opts = " ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci"
	default:
		id, text = "INTEGER PRIMARY KEY AUTOINCREMENT", "TEXT"
	}
	return strings.NewReplacer("{{ID}}", id, "{{TEXT}}", text, "{{OPTS}}", opts).Replace(stmt)
}

// Migrate brings the schema up to date.
func (db *DB) Migrate(ctx context.Context) error {
	if _, err := db.Exec(ctx, db.expand(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER NOT NULL PRIMARY KEY,
		applied_at BIGINT NOT NULL
	){{OPTS}}`)); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	var current int
	if err := db.QueryRow(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&current); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if current > len(migrations) {
		return fmt.Errorf("database schema version %d is newer than this build supports (%d)", current, len(migrations))
	}
	for i := current; i < len(migrations); i++ {
		version := i + 1
		err := db.InTx(ctx, func(tx Querier) error {
			for _, stmt := range migrations[i] {
				if _, err := tx.Exec(ctx, db.expand(stmt)); err != nil {
					return fmt.Errorf("%w\n%s", err, stmt)
				}
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, version, time.Now().Unix())
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %d: %w", version, err)
		}
	}
	return nil
}

// GetSetting reads a value from the settings table.
func (db *DB) GetSetting(ctx context.Context, name string) (string, error) {
	var v string
	err := db.QueryRow(ctx, `SELECT value FROM settings WHERE name = ?`, name).Scan(&v)
	return v, NotFound(err)
}

// SetSetting writes a value to the settings table.
func (db *DB) SetSetting(ctx context.Context, name, value string) error {
	return db.InTx(ctx, func(tx Querier) error {
		res, err := tx.Exec(ctx, `UPDATE settings SET value = ? WHERE name = ?`, value, name)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
		// MySQL reports 0 affected rows when the value is unchanged, so check
		// for existence before inserting.
		var exists int
		err = tx.QueryRow(ctx, `SELECT COUNT(*) FROM settings WHERE name = ?`, name).Scan(&exists)
		if err != nil || exists > 0 {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO settings (name, value) VALUES (?, ?)`, name, value)
		return err
	})
}
