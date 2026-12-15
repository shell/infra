// Package store persists alert threads, silences and pending media digest
// events in SQLite.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

type AlertState struct {
	Fingerprint string
	Labels      map[string]string
	Annotations map[string]string
	StartsAt    time.Time
	EndsAt      time.Time
	Resolved    bool
}

type Thread struct {
	ID              int64
	GroupKey        string
	RootMsgID       int
	Status          string // "open" | "closed"
	StartedAt       time.Time
	AckedAt         *time.Time
	LastPayloadHash string
	LastNotifiedAt  time.Time // last root/reply sent for this thread; gates reminders
	Alerts          map[string]AlertState
	CommonLabels    map[string]string
	GrafanaURL      string // root's Grafana button target; "" = no button
}

type DigestEvent struct {
	ID         int64
	Key        string
	App        string
	Kind       string
	Body       []byte
	ReceivedAt time.Time
}

// DigestMessage is the live Telegram message of an open media burst: posted at
// the burst's first event and edited as more events of the same key arrive.
type DigestMessage struct {
	Key     string
	MsgID   int
	FirstAt time.Time // first event of the burst
	LastAt  time.Time // latest event of the burst
	Dirty   bool      // events arrived since the message was last rendered
}

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS threads (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	group_key TEXT NOT NULL,
	root_msg_id INTEGER NOT NULL,
	status TEXT NOT NULL,
	started_at INTEGER NOT NULL,
	acked_at INTEGER,
	last_payload_hash TEXT NOT NULL,
	last_notified_at INTEGER NOT NULL,
	alerts TEXT NOT NULL,
	common_labels TEXT NOT NULL,
	grafana_url TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS threads_open_group ON threads(group_key) WHERE status = 'open';
CREATE INDEX IF NOT EXISTS threads_root ON threads(root_msg_id);
CREATE TABLE IF NOT EXISTS silences (
	silence_id TEXT PRIMARY KEY,
	thread_id INTEGER NOT NULL,
	until INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS digest_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	key TEXT NOT NULL,
	app TEXT NOT NULL,
	kind TEXT NOT NULL,
	body BLOB NOT NULL,
	received_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS digest_events_key ON digest_events(key);
CREATE TABLE IF NOT EXISTS digest_messages (
	key TEXT PRIMARY KEY,
	msg_id INTEGER NOT NULL,
	first_at INTEGER NOT NULL,
	last_at INTEGER NOT NULL,
	dirty INTEGER NOT NULL
);
`

func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// Single connection: serialises writes and avoids SQLITE_BUSY between pooled conns.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Ping checks that the database is reachable.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func toMs(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().UnixMilli()
}

func fromMs(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

const threadCols = `id, group_key, root_msg_id, status, started_at, acked_at, last_payload_hash, last_notified_at, alerts, common_labels, grafana_url`

type scanner interface{ Scan(dest ...any) error }

func scanThread(row scanner) (*Thread, error) {
	var (
		t                      Thread
		started, notified      int64
		acked                  sql.NullInt64
		alertsJSON, labelsJSON string
	)
	if err := row.Scan(&t.ID, &t.GroupKey, &t.RootMsgID, &t.Status, &started, &acked, &t.LastPayloadHash, &notified, &alertsJSON, &labelsJSON, &t.GrafanaURL); err != nil {
		return nil, err
	}
	t.StartedAt = fromMs(started)
	t.LastNotifiedAt = fromMs(notified)
	if acked.Valid {
		a := fromMs(acked.Int64)
		t.AckedAt = &a
	}
	if err := json.Unmarshal([]byte(alertsJSON), &t.Alerts); err != nil {
		return nil, fmt.Errorf("decode alerts: %w", err)
	}
	if err := json.Unmarshal([]byte(labelsJSON), &t.CommonLabels); err != nil {
		return nil, fmt.Errorf("decode common labels: %w", err)
	}
	return &t, nil
}

func (s *Store) queryThread(where string, arg any) (*Thread, error) {
	t, err := scanThread(s.db.QueryRow(`SELECT `+threadCols+` FROM threads WHERE `+where+` ORDER BY id DESC LIMIT 1`, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

// OpenThreads returns every open thread, oldest first.
func (s *Store) OpenThreads() ([]*Thread, error) {
	rows, err := s.db.Query(`SELECT ` + threadCols + ` FROM threads WHERE status = 'open' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Thread
	for rows.Next() {
		t, err := scanThread(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// OpenThread returns the open thread for groupKey, or nil, nil if none.
func (s *Store) OpenThread(groupKey string) (*Thread, error) {
	return s.queryThread(`group_key = ? AND status = 'open'`, groupKey)
}

// LatestThread returns the newest thread for groupKey in any status, or
// nil, nil if none.
func (s *Store) LatestThread(groupKey string) (*Thread, error) {
	return s.queryThread(`group_key = ?`, groupKey)
}

func (s *Store) ThreadByRoot(rootMsgID int) (*Thread, error) {
	return s.queryThread(`root_msg_id = ?`, rootMsgID)
}

func (s *Store) ThreadByID(id int64) (*Thread, error) {
	return s.queryThread(`id = ?`, id)
}

// SaveThread inserts when t.ID == 0 (setting it), otherwise updates.
func (s *Store) SaveThread(t *Thread) error {
	alerts, err := json.Marshal(t.Alerts)
	if err != nil {
		return err
	}
	labels, err := json.Marshal(t.CommonLabels)
	if err != nil {
		return err
	}
	var acked any
	if t.AckedAt != nil {
		acked = toMs(*t.AckedAt)
	}
	if t.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO threads (group_key, root_msg_id, status, started_at, acked_at, last_payload_hash, last_notified_at, alerts, common_labels, grafana_url)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			t.GroupKey, t.RootMsgID, t.Status, toMs(t.StartedAt), acked, t.LastPayloadHash, toMs(t.LastNotifiedAt), string(alerts), string(labels), t.GrafanaURL)
		if err != nil {
			return err
		}
		t.ID, err = res.LastInsertId()
		return err
	}
	_, err = s.db.Exec(`UPDATE threads SET group_key=?, root_msg_id=?, status=?, started_at=?, acked_at=?, last_payload_hash=?, last_notified_at=?, alerts=?, common_labels=?, grafana_url=? WHERE id=?`,
		t.GroupKey, t.RootMsgID, t.Status, toMs(t.StartedAt), acked, t.LastPayloadHash, toMs(t.LastNotifiedAt), string(alerts), string(labels), t.GrafanaURL, t.ID)
	return err
}

func (s *Store) AddSilence(threadID int64, silenceID string, until time.Time) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO silences (silence_id, thread_id, until) VALUES (?,?,?)`, silenceID, threadID, toMs(until))
	return err
}

// HasSilence reports whether silenceID is recorded.
func (s *Store) HasSilence(silenceID string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM silences WHERE silence_id = ?`, silenceID).Scan(&n)
	return n > 0, err
}

func (s *Store) RemoveSilence(silenceID string) error {
	_, err := s.db.Exec(`DELETE FROM silences WHERE silence_id = ?`, silenceID)
	return err
}

func (s *Store) AddDigestEvent(e DigestEvent) error {
	_, err := s.db.Exec(`INSERT INTO digest_events (key, app, kind, body, received_at) VALUES (?,?,?,?,?)`,
		e.Key, e.App, e.Kind, e.Body, toMs(e.ReceivedAt))
	return err
}

// PendingDigests returns all stored events grouped by Key, ordered by ReceivedAt.
func (s *Store) PendingDigests() (map[string][]DigestEvent, error) {
	rows, err := s.db.Query(`SELECT id, key, app, kind, body, received_at FROM digest_events ORDER BY received_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]DigestEvent{}
	for rows.Next() {
		var e DigestEvent
		var ms int64
		if err := rows.Scan(&e.ID, &e.Key, &e.App, &e.Kind, &e.Body, &ms); err != nil {
			return nil, err
		}
		e.ReceivedAt = fromMs(ms)
		out[e.Key] = append(out[e.Key], e)
	}
	return out, rows.Err()
}

// DigestEvents returns the stored events of one key, ordered by ReceivedAt.
func (s *Store) DigestEvents(key string) ([]DigestEvent, error) {
	rows, err := s.db.Query(`SELECT id, key, app, kind, body, received_at FROM digest_events WHERE key = ? ORDER BY received_at, id`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DigestEvent
	for rows.Next() {
		var e DigestEvent
		var ms int64
		if err := rows.Scan(&e.ID, &e.Key, &e.App, &e.Kind, &e.Body, &ms); err != nil {
			return nil, err
		}
		e.ReceivedAt = fromMs(ms)
		out = append(out, e)
	}
	return out, rows.Err()
}

// DeleteDigest removes a key's events and its live message (the burst is over).
func (s *Store) DeleteDigest(key string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM digest_events WHERE key = ?`, key); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM digest_messages WHERE key = ?`, key); err != nil {
		return err
	}
	return tx.Commit()
}

// AllDigestEvents returns every stored event, ordered by ReceivedAt.
func (s *Store) AllDigestEvents() ([]DigestEvent, error) {
	rows, err := s.db.Query(`SELECT id, key, app, kind, body, received_at FROM digest_events ORDER BY received_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DigestEvent
	for rows.Next() {
		var e DigestEvent
		var ms int64
		if err := rows.Scan(&e.ID, &e.Key, &e.App, &e.Kind, &e.Body, &ms); err != nil {
			return nil, err
		}
		e.ReceivedAt = fromMs(ms)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ClearDigests removes all stored events and live messages (the burst is over).
func (s *Store) ClearDigests() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM digest_events`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM digest_messages`); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteDigestMessage forgets one live message, keeping all events.
func (s *Store) DeleteDigestMessage(key string) error {
	_, err := s.db.Exec(`DELETE FROM digest_messages WHERE key = ?`, key)
	return err
}

// SaveDigestMessage inserts or replaces the live message of a key.
func (s *Store) SaveDigestMessage(m DigestMessage) error {
	_, err := s.db.Exec(`INSERT INTO digest_messages (key, msg_id, first_at, last_at, dirty) VALUES (?,?,?,?,?)
		ON CONFLICT(key) DO UPDATE SET msg_id=excluded.msg_id, first_at=excluded.first_at, last_at=excluded.last_at, dirty=excluded.dirty`,
		m.Key, m.MsgID, toMs(m.FirstAt), toMs(m.LastAt), m.Dirty)
	return err
}

// DigestMessages returns the live message of every open burst, by key.
func (s *Store) DigestMessages() (map[string]DigestMessage, error) {
	rows, err := s.db.Query(`SELECT key, msg_id, first_at, last_at, dirty FROM digest_messages`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]DigestMessage{}
	for rows.Next() {
		var m DigestMessage
		var first, last int64
		if err := rows.Scan(&m.Key, &m.MsgID, &first, &last, &m.Dirty); err != nil {
			return nil, err
		}
		m.FirstAt, m.LastAt = fromMs(first), fromMs(last)
		out[m.Key] = m
	}
	return out, rows.Err()
}
