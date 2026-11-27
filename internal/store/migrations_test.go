package store

import (
	"context"
	"path/filepath"
	"testing"
)

// TestUpgradeBackfillsRefs upgrades a v0.1.3-era database (migrations 1-2)
// with existing songs and checks they get unique random public ids.
func TestUpgradeBackfillsRefs(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, SQLite, filepath.Join(t.TempDir(), "up.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.migrateTo(ctx, 2); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO users (username, display_name, password_hash, is_admin, disabled, created_at) VALUES ('u', 'U', 'x', FALSE, FALSE, 1)`,
		`INSERT INTO leagues (name, description, is_public, status, indefinite, submissions_per_user, points_per_voter,
			max_points_per_song, submission_secs, voting_secs, gap_secs, anonymous, penalize_no_vote, early_advance, created_at)
			VALUES ('L', '', FALSE, 'active', FALSE, 1, 10, 5, 3600, 3600, 0, TRUE, TRUE, TRUE, 1)`,
		`INSERT INTO rounds (league_id, seq, title, description, status, submission_secs, voting_secs, created_at)
			VALUES (1, 1, 'R', '', 'voting', 3600, 3600, 1)`,
		`INSERT INTO submissions (round_id, user_id, provider, provider_id, url, embed_url, title, artist, artwork_url, note, created_at)
			VALUES (1, 1, 'youtube', 'a', '', '', 'A', '', '', '', 1)`,
		`INSERT INTO submissions (round_id, user_id, provider, provider_id, url, embed_url, title, artist, artwork_url, note, created_at)
			VALUES (1, 1, 'youtube', 'b', '', '', 'B', '', '', '', 1)`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var blank, distinct int
	if err := db.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM submissions WHERE ref = ''), (SELECT COUNT(DISTINCT ref) FROM submissions)`).Scan(&blank, &distinct); err != nil {
		t.Fatal(err)
	}
	if blank != 0 || distinct != 2 {
		t.Fatalf("expected 2 distinct backfilled refs, got blank=%d distinct=%d", blank, distinct)
	}
}
