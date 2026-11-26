// Package notify stores in-app notifications and fans them out as Web Push
// messages to every browser a user has subscribed.
package notify

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/FizzyGalacticus/bside/internal/apperr"
	"github.com/FizzyGalacticus/bside/internal/store"
	"github.com/FizzyGalacticus/bside/internal/webpush"
)

const settingVAPIDPrivate = "vapid_private_key"

// Message is a notification to deliver.
type Message struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Link  string `json:"link"` // in-app path, e.g. "#/r/12"
}

// Notification is a stored in-app notification.
type Notification struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	Link      string `json:"link"`
	Read      bool   `json:"read"`
	CreatedAt int64  `json:"createdAt"`
}

// Notifier is what other packages depend on to alert users.
type Notifier interface {
	Notify(ctx context.Context, userIDs []int64, msg Message) error
}

// Service implements Notifier plus inbox and subscription management.
type Service struct {
	db     *store.DB
	sender *webpush.Sender
	log    *slog.Logger
	wg     sync.WaitGroup
	sem    chan struct{}
}

var _ Notifier = (*Service)(nil)

// NewService loads (or creates) the VAPID keys and returns a ready service.
func NewService(ctx context.Context, db *store.DB, subject string, log *slog.Logger) (*Service, error) {
	keys, err := loadKeys(ctx, db)
	if err != nil {
		return nil, err
	}
	return &Service{
		db:     db,
		sender: &webpush.Sender{Keys: keys, Subject: subject},
		log:    log,
		sem:    make(chan struct{}, 8),
	}, nil
}

func loadKeys(ctx context.Context, db *store.DB) (*webpush.Keys, error) {
	priv, err := db.GetSetting(ctx, settingVAPIDPrivate)
	if err == nil {
		return webpush.ParseKeys(priv)
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	keys, err := webpush.GenerateKeys()
	if err != nil {
		return nil, err
	}
	return keys, db.SetSetting(ctx, settingVAPIDPrivate, keys.PrivateString())
}

// PublicKey is the VAPID application server key for the browser.
func (s *Service) PublicKey() string { return s.sender.Keys.PublicString() }

// Wait blocks until in-flight push deliveries finish (used at shutdown).
func (s *Service) Wait() { s.wg.Wait() }

// Notify stores a notification for each user and pushes it to their devices.
func (s *Service) Notify(ctx context.Context, userIDs []int64, msg Message) error {
	now := time.Now().Unix()
	msg.Title = truncate(msg.Title, 255)
	msg.Link = truncate(msg.Link, 512)
	seen := map[int64]bool{}
	for _, uid := range userIDs {
		if seen[uid] {
			continue
		}
		seen[uid] = true
		if _, err := s.db.Exec(ctx,
			`INSERT INTO notifications (user_id, title, body, link, is_read, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			uid, msg.Title, msg.Body, msg.Link, false, now); err != nil {
			return err
		}
		s.pushAsync(uid, msg)
	}
	return nil
}

type subRow struct {
	id  int64
	sub webpush.Subscription
}

func (s *Service) pushAsync(userID int64, msg Message) {
	s.wg.Go(func() {
		s.sem <- struct{}{}
		defer func() { <-s.sem }()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		subs, err := s.subscriptions(ctx, userID)
		if err != nil {
			s.log.Error("load push subscriptions", "user", userID, "err", err)
			return
		}
		payload, _ := json.Marshal(msg)
		for _, sr := range subs {
			err := s.sender.Send(ctx, sr.sub, payload)
			if errors.Is(err, webpush.ErrGone) {
				_, _ = s.db.Exec(ctx, `DELETE FROM push_subscriptions WHERE id = ?`, sr.id)
				continue
			}
			if err != nil {
				s.log.Warn("web push failed", "user", userID, "err", err)
			}
		}
	})
}

func (s *Service) subscriptions(ctx context.Context, userID int64) ([]subRow, error) {
	rows, err := s.db.Query(ctx, `SELECT id, endpoint, p256dh, auth FROM push_subscriptions WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []subRow
	for rows.Next() {
		var r subRow
		if err := rows.Scan(&r.id, &r.sub.Endpoint, &r.sub.Keys.P256dh, &r.sub.Keys.Auth); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Subscribe registers a browser push subscription for a user.
func (s *Service) Subscribe(ctx context.Context, userID int64, sub webpush.Subscription) error {
	if !strings.HasPrefix(sub.Endpoint, "https://") || sub.Keys.P256dh == "" || sub.Keys.Auth == "" {
		return apperr.BadRequest("invalid push subscription")
	}
	return s.db.InTx(ctx, func(tx store.Querier) error {
		if _, err := tx.Exec(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ?`, sub.Endpoint); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO push_subscriptions (user_id, endpoint, p256dh, auth, created_at) VALUES (?, ?, ?, ?, ?)`,
			userID, sub.Endpoint, sub.Keys.P256dh, sub.Keys.Auth, time.Now().Unix())
		return err
	})
}

// Unsubscribe removes a browser push subscription.
func (s *Service) Unsubscribe(ctx context.Context, userID int64, endpoint string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM push_subscriptions WHERE user_id = ? AND endpoint = ?`, userID, endpoint)
	return err
}

// List returns a user's most recent notifications and their unread count.
func (s *Service) List(ctx context.Context, userID int64, limit int) ([]Notification, int, error) {
	rows, err := s.db.Query(ctx, `SELECT id, title, body, link, is_read, created_at FROM notifications
		WHERE user_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Notification{}
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.ID, &n.Title, &n.Body, &n.Link, &n.Read, &n.CreatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	var unread int
	err = s.db.QueryRow(ctx, `SELECT COUNT(*) FROM notifications WHERE user_id = ? AND is_read = FALSE`, userID).Scan(&unread)
	return out, unread, err
}

// MarkRead marks the given notifications (or all, when ids is empty) read.
func (s *Service) MarkRead(ctx context.Context, userID int64, ids []int64) error {
	if len(ids) == 0 {
		_, err := s.db.Exec(ctx, `UPDATE notifications SET is_read = ? WHERE user_id = ?`, true, userID)
		return err
	}
	args := append([]any{true, userID}, store.Int64Args(ids)...)
	_, err := s.db.Exec(ctx, `UPDATE notifications SET is_read = ? WHERE user_id = ? AND id IN (`+store.Placeholders(len(ids))+`)`, args...)
	return err
}

// Prune deletes read notifications older than the cutoff.
func (s *Service) Prune(ctx context.Context, olderThan time.Duration) error {
	_, err := s.db.Exec(ctx, `DELETE FROM notifications WHERE is_read = ? AND created_at < ?`,
		true, time.Now().Add(-olderThan).Unix())
	return err
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
