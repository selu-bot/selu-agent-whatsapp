// Package store is the skill's private store: one SQLite database per
// person, encrypted as a whole with a key handed in from outside.  It holds
// the link's session keys (the library's own tables) and a short rolling
// window of messages (the selu_ tables).  Nothing in the directory is
// readable without the key: the database, its journal and its write-ahead
// log all go through the same cipher (Adiantum, see the adiantum VFS of
// ncruces/go-sqlite3).
package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/vfs/adiantum"
)

// FileName is the database file inside the store's directory.
const FileName = "whatsapp.db"

// Driver is the database/sql driver name the store is opened with.  The
// library's session tables use the same connection pool.
const Driver = "sqlite3"

var (
	// ErrWrongKey means the store exists and the key does not open it.
	ErrWrongKey = errors.New("the store can't be opened with this key")
	// ErrUnavailable means the directory can't be used.
	ErrUnavailable = errors.New("the store's directory can't be used")
)

// States of a stored message.
const (
	Pending  = 0 // waits to be reported
	Reported = 1 // went out in an item
	Kept     = 2 // kept for reading, never reported
	Seen     = 3 // the person read or answered it before it was reported
)

// Store is an open store.
type Store struct {
	db  *sql.DB
	dir string
}

const schema = `
CREATE TABLE IF NOT EXISTS selu_meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS selu_chats (
	chat_id          TEXT PRIMARY KEY,
	kind             TEXT NOT NULL,
	name             TEXT NOT NULL DEFAULT '',
	last_incoming_at INTEGER NOT NULL DEFAULT 0,
	last_outgoing_at INTEGER NOT NULL DEFAULT 0,
	last_message_at  INTEGER NOT NULL DEFAULT 0,
	new_reported_at  INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS selu_messages (
	chat_id       TEXT NOT NULL,
	msg_id        TEXT NOT NULL,
	sender        TEXT NOT NULL DEFAULT '',
	sender_name   TEXT NOT NULL DEFAULT '',
	from_me       INTEGER NOT NULL DEFAULT 0,
	ts            INTEGER NOT NULL,
	text          TEXT NOT NULL DEFAULT '',
	media         TEXT NOT NULL DEFAULT '',
	mentions_me   INTEGER NOT NULL DEFAULT 0,
	replies_to_me INTEGER NOT NULL DEFAULT 0,
	quoted_id     TEXT NOT NULL DEFAULT '',
	state         INTEGER NOT NULL DEFAULT 2,
	signal        TEXT NOT NULL DEFAULT '',
	read_at       INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (chat_id, msg_id)
);
CREATE INDEX IF NOT EXISTS selu_messages_ts ON selu_messages (chat_id, ts);
CREATE INDEX IF NOT EXISTS selu_messages_state ON selu_messages (state);
CREATE TABLE IF NOT EXISTS selu_items (
	seq        INTEGER PRIMARY KEY AUTOINCREMENT,
	signal     TEXT NOT NULL,
	body       TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS selu_sends (
	chat_id    TEXT NOT NULL,
	msg_id     TEXT NOT NULL,
	ts         INTEGER NOT NULL,
	revoked_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (chat_id, msg_id)
);
`

// Open opens the store in dir with key, creating it if there is none.
func Open(dir string, key [32]byte) (*Store, error) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrUnavailable, dir)
	}
	path := filepath.Join(dir, FileName)
	dsn := "file:" + filepath.ToSlash(path) +
		"?vfs=adiantum" +
		"&hexkey=" + hex.EncodeToString(key[:]) +
		"&_pragma=busy_timeout(10000)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=temp_store(memory)" +
		"&_pragma=secure_delete(1)" +
		"&_pragma=journal_mode(wal)"
	db, err := sql.Open(Driver, dsn)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	// The library and the skill share the pool.  A few connections, so a
	// query made while another result is still being read can't wait on
	// itself; the write-ahead log lets them read while one writes.
	db.SetMaxOpenConns(4)
	// Reading the schema is what tells a wrong key: with it the first page
	// is noise, not a database.
	var n int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&n); err != nil {
		db.Close()
		if isNotADatabase(err) {
			return nil, ErrWrongKey
		}
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return &Store{db: db, dir: dir}, nil
}

func isNotADatabase(err error) bool {
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "not a database") || strings.Contains(text, "malformed") ||
		strings.Contains(text, "notadb") || strings.Contains(text, "corrupt")
}

// Dir is the directory the store lives in: the person's private volume.
func (s *Store) Dir() string { return s.dir }

// DB is the connection pool, for the library's own tables.
func (s *Store) DB() *sql.DB { return s.db }

// Close closes the store.
func (s *Store) Close() error { return s.db.Close() }

// Destroy closes the store and removes every file of it.
func (s *Store) Destroy() error {
	s.db.Close()
	return Remove(s.dir)
}

// Remove deletes every file of a store in dir, opened or not.
func Remove(dir string) error {
	matches, err := filepath.Glob(filepath.Join(dir, FileName+"*"))
	if err != nil {
		return err
	}
	var first error
	for _, m := range matches {
		if err := os.Remove(m); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// ------------------------------------------------------------------ meta

// Meta reads a value, "" if there is none.
func (s *Store) Meta(key string) string {
	var v string
	_ = s.db.QueryRow("SELECT value FROM selu_meta WHERE key = ?", key).Scan(&v)
	return v
}

// SetMeta writes a value.
func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec("INSERT INTO selu_meta (key, value) VALUES (?, ?) "+
		"ON CONFLICT (key) DO UPDATE SET value = excluded.value", key, value)
	return err
}

// ----------------------------------------------------------------- chats

// Chat is what the store knows about a chat.
type Chat struct {
	ID             string
	Kind           string
	Name           string
	LastIncomingAt time.Time
	LastOutgoingAt time.Time
	LastMessageAt  time.Time
	NewReportedAt  time.Time
}

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func fromUnix(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(v, 0).UTC()
}

// NoteChat makes sure a chat exists and, if name is not empty, sets its
// name.
func (s *Store) NoteChat(id, kind, name string) error {
	_, err := s.db.Exec("INSERT INTO selu_chats (chat_id, kind, name) VALUES (?, ?, ?) "+
		"ON CONFLICT (chat_id) DO UPDATE SET name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE name END",
		id, kind, name)
	return err
}

// TouchChat records that a message came in or went out at t.
func (s *Store) TouchChat(id string, t time.Time, incoming bool) error {
	col := "last_outgoing_at"
	if incoming {
		col = "last_incoming_at"
	}
	_, err := s.db.Exec("UPDATE selu_chats SET "+col+" = max("+col+", ?), "+
		"last_message_at = max(last_message_at, ?) WHERE chat_id = ?", unix(t), unix(t), id)
	return err
}

// SetNewReported records that "someone new wrote" was reported for a chat.
func (s *Store) SetNewReported(id string, t time.Time) error {
	_, err := s.db.Exec("UPDATE selu_chats SET new_reported_at = ? WHERE chat_id = ?", unix(t), id)
	return err
}

const chatCols = "chat_id, kind, name, last_incoming_at, last_outgoing_at, last_message_at, new_reported_at"

func scanChat(row interface{ Scan(...any) error }) (Chat, error) {
	var c Chat
	var in, out, last, reported int64
	err := row.Scan(&c.ID, &c.Kind, &c.Name, &in, &out, &last, &reported)
	c.LastIncomingAt, c.LastOutgoingAt = fromUnix(in), fromUnix(out)
	c.LastMessageAt, c.NewReportedAt = fromUnix(last), fromUnix(reported)
	return c, err
}

// Chat returns a chat, and whether it is known.
func (s *Store) Chat(id string) (Chat, bool) {
	c, err := scanChat(s.db.QueryRow("SELECT "+chatCols+" FROM selu_chats WHERE chat_id = ?", id))
	return c, err == nil
}

func (s *Store) chats(query string, args ...any) ([]Chat, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Chat
	for rows.Next() {
		c, err := scanChat(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RecentChats lists the chats with the newest messages first.
func (s *Store) RecentChats(limit int) ([]Chat, error) {
	return s.chats("SELECT "+chatCols+" FROM selu_chats WHERE last_message_at > 0 "+
		"ORDER BY last_message_at DESC LIMIT ?", limit)
}

// FindChats finds chats whose name or id contains the text.
func (s *Store) FindChats(text string, limit int) ([]Chat, error) {
	like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(text)) + "%"
	return s.chats("SELECT "+chatCols+" FROM selu_chats "+
		`WHERE lower(name) LIKE ? ESCAPE '\' OR chat_id LIKE ? ESCAPE '\' `+
		"ORDER BY last_message_at DESC LIMIT ?", like, like, limit)
}

// -------------------------------------------------------------- messages

// Message is a stored message.
type Message struct {
	Chat        string
	ID          string
	Sender      string
	SenderName  string
	FromMe      bool
	Time        time.Time
	Text        string
	Media       string
	MentionsMe  bool
	RepliesToMe bool
	QuotedID    string
	State       int
	Signal      string
	ReadAt      time.Time
}

// AddMessage stores a message.  It reports false if the message was there
// already; a stored message is never changed by arriving again.
func (s *Store) AddMessage(m Message) (bool, error) {
	res, err := s.db.Exec("INSERT OR IGNORE INTO selu_messages "+
		"(chat_id, msg_id, sender, sender_name, from_me, ts, text, media, mentions_me, replies_to_me, quoted_id, state, signal) "+
		"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		m.Chat, m.ID, m.Sender, m.SenderName, m.FromMe, unix(m.Time), m.Text, m.Media,
		m.MentionsMe, m.RepliesToMe, m.QuotedID, m.State, m.Signal)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

const msgCols = "chat_id, msg_id, sender, sender_name, from_me, ts, text, media, mentions_me, replies_to_me, quoted_id, state, signal, read_at"

func scanMessage(row interface{ Scan(...any) error }) (Message, error) {
	var m Message
	var ts, readAt int64
	err := row.Scan(&m.Chat, &m.ID, &m.Sender, &m.SenderName, &m.FromMe, &ts, &m.Text, &m.Media,
		&m.MentionsMe, &m.RepliesToMe, &m.QuotedID, &m.State, &m.Signal, &readAt)
	m.Time, m.ReadAt = fromUnix(ts), fromUnix(readAt)
	return m, err
}

func (s *Store) messages(query string, args ...any) ([]Message, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Message returns one message, and whether it is in the store.
func (s *Store) Message(chat, id string) (Message, bool) {
	m, err := scanMessage(s.db.QueryRow("SELECT "+msgCols+" FROM selu_messages WHERE chat_id = ? AND msg_id = ?", chat, id))
	return m, err == nil
}

// Messages returns up to limit messages of a chat before a time (zero: the
// newest), oldest first.
func (s *Store) Messages(chat string, before time.Time, limit int) ([]Message, error) {
	bound := int64(1) << 62
	if !before.IsZero() {
		bound = before.Unix()
	}
	out, err := s.messages("SELECT "+msgCols+" FROM selu_messages WHERE chat_id = ? AND ts < ? "+
		"ORDER BY ts DESC, rowid DESC LIMIT ?", chat, bound, limit)
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, err
}

// Pending returns the messages of a chat that wait to be reported, oldest
// first.
func (s *Store) Pending(chat string) ([]Message, error) {
	return s.messages("SELECT "+msgCols+" FROM selu_messages WHERE chat_id = ? AND state = ? "+
		"ORDER BY ts, rowid", chat, Pending)
}

// PendingChats returns the chats that have messages waiting.
func (s *Store) PendingChats() ([]string, error) {
	rows, err := s.db.Query("SELECT DISTINCT chat_id FROM selu_messages WHERE state = ?", Pending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetState sets the state of the pending messages of a chat.  ids nil: all
// of them.
func (s *Store) SetState(chat string, ids []string, state int) error {
	if ids == nil {
		_, err := s.db.Exec("UPDATE selu_messages SET state = ? WHERE chat_id = ? AND state = ?", state, chat, Pending)
		return err
	}
	for _, id := range ids {
		if _, err := s.db.Exec("UPDATE selu_messages SET state = ? WHERE chat_id = ? AND msg_id = ? AND state = ?",
			state, chat, id, Pending); err != nil {
			return err
		}
	}
	return nil
}

// NoteRead records that the person read messages on their phone.  ids nil:
// every incoming message of the chat up to t.
func (s *Store) NoteRead(chat string, ids []string, t time.Time) error {
	if ids == nil {
		_, err := s.db.Exec("UPDATE selu_messages SET read_at = ? WHERE chat_id = ? AND from_me = 0 AND read_at = 0 AND ts <= ?",
			unix(t), chat, unix(t))
		return err
	}
	for _, id := range ids {
		if _, err := s.db.Exec("UPDATE selu_messages SET read_at = ? WHERE chat_id = ? AND msg_id = ? AND read_at = 0",
			unix(t), chat, id); err != nil {
			return err
		}
	}
	return nil
}

// SetText replaces the text of a message (an edit).
func (s *Store) SetText(chat, id, text string) error {
	_, err := s.db.Exec("UPDATE selu_messages SET text = ? WHERE chat_id = ? AND msg_id = ?", text, chat, id)
	return err
}

// DeleteMessage removes a message (deleted for everyone by its sender).
func (s *Store) DeleteMessage(chat, id string) error {
	_, err := s.db.Exec("DELETE FROM selu_messages WHERE chat_id = ? AND msg_id = ?", chat, id)
	return err
}

// AnsweredAfter reports whether the person wrote into the chat after t.
func (s *Store) AnsweredAfter(chat string, t time.Time) bool {
	var n int
	_ = s.db.QueryRow("SELECT count(*) FROM selu_messages WHERE chat_id = ? AND from_me = 1 AND ts >= ?",
		chat, unix(t)).Scan(&n)
	return n > 0
}

// ----------------------------------------------------------------- items

// Item is a reported item as the listener sends it.
type Item struct {
	Seq    int64
	Signal string
	Body   string // JSON
}

// AddItem keeps an item for the listener and returns its sequence number.
func (s *Store) AddItem(signal, body string, now time.Time) (int64, error) {
	res, err := s.db.Exec("INSERT INTO selu_items (signal, body, created_at) VALUES (?, ?, ?)", signal, body, unix(now))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ItemsAfter returns the items of a signal after a sequence number.
func (s *Store) ItemsAfter(signal string, seq int64, limit int) ([]Item, error) {
	rows, err := s.db.Query("SELECT seq, signal, body FROM selu_items WHERE signal = ? AND seq > ? ORDER BY seq LIMIT ?",
		signal, seq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.Seq, &it.Signal, &it.Body); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// LastSeq is the sequence number of the newest item, 0 if there is none.
func (s *Store) LastSeq() int64 {
	var seq sql.NullInt64
	_ = s.db.QueryRow("SELECT max(seq) FROM selu_items").Scan(&seq)
	return seq.Int64
}

// ----------------------------------------------------------------- sends

// Send is a message the skill sent.
type Send struct {
	Chat      string
	ID        string
	Time      time.Time
	RevokedAt time.Time
}

// RecordSend notes that the skill sent a message.
func (s *Store) RecordSend(chat, id string, t time.Time) error {
	_, err := s.db.Exec("INSERT OR IGNORE INTO selu_sends (chat_id, msg_id, ts) VALUES (?, ?, ?)", chat, id, unix(t))
	return err
}

// SendsSince counts the messages the skill sent since t.
func (s *Store) SendsSince(t time.Time) int {
	var n int
	_ = s.db.QueryRow("SELECT count(*) FROM selu_sends WHERE ts > ?", unix(t)).Scan(&n)
	return n
}

// OldestSendSince returns the time of the oldest send since t.
func (s *Store) OldestSendSince(t time.Time) time.Time {
	var ts sql.NullInt64
	_ = s.db.QueryRow("SELECT min(ts) FROM selu_sends WHERE ts > ?", unix(t)).Scan(&ts)
	return fromUnix(ts.Int64)
}

// SentBySkill returns the record of a message the skill sent.
func (s *Store) SentBySkill(chat, id string) (Send, bool) {
	var out Send
	var ts, revoked int64
	err := s.db.QueryRow("SELECT chat_id, msg_id, ts, revoked_at FROM selu_sends WHERE chat_id = ? AND msg_id = ?", chat, id).
		Scan(&out.Chat, &out.ID, &ts, &revoked)
	out.Time, out.RevokedAt = fromUnix(ts), fromUnix(revoked)
	return out, err == nil
}

// MarkRevoked notes that a sent message was deleted for everyone.
func (s *Store) MarkRevoked(chat, id string, t time.Time) error {
	_, err := s.db.Exec("UPDATE selu_sends SET revoked_at = ? WHERE chat_id = ? AND msg_id = ?", unix(t), chat, id)
	return err
}

// ----------------------------------------------------------- housekeeping

// Prune removes messages, items and send records older than cutoff.
func (s *Store) Prune(cutoff time.Time) error {
	for _, q := range []string{
		"DELETE FROM selu_messages WHERE ts < ?",
		"DELETE FROM selu_items WHERE created_at < ?",
		"DELETE FROM selu_sends WHERE ts < ?",
	} {
		if _, err := s.db.Exec(q, unix(cutoff)); err != nil {
			return err
		}
	}
	return nil
}

// WipeContent removes every message, chat, item and send record and keeps
// the meta values.
func (s *Store) WipeContent(ctx context.Context) error {
	for _, table := range []string{"selu_messages", "selu_chats", "selu_items", "selu_sends"} {
		if _, err := s.db.ExecContext(ctx, "DELETE FROM "+table); err != nil {
			return err
		}
	}
	return nil
}
