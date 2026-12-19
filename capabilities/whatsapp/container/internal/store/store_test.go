package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var (
	keyA = [32]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32}
	keyB = [32]byte{32, 31, 30, 29, 28, 27, 26, 25, 24, 23, 22, 21, 20, 19, 18, 17, 16, 15, 14, 13, 12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1}
	t0   = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
)

const (
	anna   = "491701111111@s.whatsapp.net"
	secret = "Der Schlüssel liegt unter der Fußmatte 4711"
)

func fill(t *testing.T, s *Store) {
	t.Helper()
	if err := s.NoteChat(anna, "direct", "Anna Beispiel"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if _, err := s.AddMessage(Message{Chat: anna, ID: "M" + string(rune('A'+i%26)) + time.Duration(i).String(), Sender: anna,
			SenderName: "Anna Beispiel", Time: t0.Add(time.Duration(i) * time.Second), Text: secret, State: Kept}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetMeta("note", secret); err != nil {
		t.Fatal(err)
	}
}

// Nothing in the store's directory is readable without the key: not the
// database, not its journal, not its write-ahead log.
func TestNothingReadableOnDisk(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, keyA)
	if err != nil {
		t.Fatal(err)
	}
	fill(t, s)

	check := func(when string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) == 0 {
			t.Fatalf("%s: the store wrote no file", when)
		}
		total := 0
		for _, e := range entries {
			raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			total += len(raw)
			t.Logf("%s: %s, %d bytes", when, e.Name(), len(raw))
			for _, plain := range []string{secret, "Fußmatte", "Anna Beispiel", "491701111111", "selu_messages", "SQLite format 3", "CREATE TABLE"} {
				if bytes.Contains(raw, []byte(plain)) {
					t.Errorf("%s: %s holds %q in the clear", when, e.Name(), plain)
				}
			}
		}
		if total < 4096 {
			t.Fatalf("%s: only %d bytes on disk; the data is not there to be checked", when, total)
		}
	}
	check("while open") // includes the write-ahead log
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	check("after closing")

	// And with the key it is all there again.
	s, err = Open(dir, keyA)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := s.Meta("note"); got != secret {
		t.Errorf("meta after reopening: %q", got)
	}
	msgs, err := s.Messages(anna, time.Time{}, 500)
	if err != nil || len(msgs) != 200 || msgs[0].Text != secret {
		t.Errorf("messages after reopening: %d, %v", len(msgs), err)
	}
}

func TestWrongKeyFailsCleanly(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, keyA)
	if err != nil {
		t.Fatal(err)
	}
	fill(t, s)
	s.Close()

	before := snapshot(t, dir)
	if _, err := Open(dir, keyB); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("wrong key: got %v, want ErrWrongKey", err)
	}
	// The failed attempt changed nothing: the right key still opens it.
	after := snapshot(t, dir)
	if len(before) != len(after) {
		t.Fatalf("the wrong key changed the files: %v -> %v", keys(before), keys(after))
	}
	for name, raw := range before {
		if !bytes.Equal(raw, after[name]) {
			t.Errorf("the wrong key changed %s", name)
		}
	}
	s, err = Open(dir, keyA)
	if err != nil {
		t.Fatalf("right key after a wrong one: %v", err)
	}
	defer s.Close()
	if got := s.Meta("note"); got != secret {
		t.Errorf("meta: %q", got)
	}
}

func snapshot(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = raw
	}
	return out
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestMissingDirectory(t *testing.T) {
	if _, err := Open(filepath.Join(t.TempDir(), "nope"), keyA); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v, want ErrUnavailable", err)
	}
}

func TestDestroyRemovesEveryFile(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, keyA)
	if err != nil {
		t.Fatal(err)
	}
	fill(t, s)
	if err := s.Destroy(); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("files left: %d", len(entries))
	}
}

func TestWindowAndStates(t *testing.T) {
	s, err := Open(t.TempDir(), keyA)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.NoteChat(anna, "direct", "")
	old := t0.Add(-15 * 24 * time.Hour)
	s.AddMessage(Message{Chat: anna, ID: "OLD", Time: old, Text: "old", State: Kept})
	s.AddMessage(Message{Chat: anna, ID: "NEW1", Time: t0, Text: "one", State: Pending, Signal: "message"})
	s.AddMessage(Message{Chat: anna, ID: "NEW2", Time: t0.Add(time.Second), Text: "two", State: Pending, Signal: "message"})
	if added, _ := s.AddMessage(Message{Chat: anna, ID: "NEW1", Time: t0, Text: "changed", State: Reported}); added {
		t.Error("a message that arrives twice was stored twice")
	}
	s.AddItem("message", `{"id":"x"}`, old)
	s.RecordSend(anna, "S-OLD", old)
	s.RecordSend(anna, "S-NEW", t0)

	if err := s.Prune(t0.Add(-14 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Message(anna, "OLD"); ok {
		t.Error("a message older than the window is still there")
	}
	if items, _ := s.ItemsAfter("message", 0, 10); len(items) != 0 {
		t.Error("an item older than the window is still there")
	}
	if _, ok := s.SentBySkill(anna, "S-OLD"); ok {
		t.Error("a send record older than the window is still there")
	}
	if n := s.SendsSince(t0.Add(-time.Hour)); n != 1 {
		t.Errorf("sends in the last hour: %d", n)
	}

	pending, _ := s.Pending(anna)
	if len(pending) != 2 || pending[0].ID != "NEW1" || pending[0].Text != "one" {
		t.Fatalf("pending: %+v", pending)
	}
	s.SetState(anna, []string{"NEW1"}, Seen)
	if pending, _ = s.Pending(anna); len(pending) != 1 || pending[0].ID != "NEW2" {
		t.Fatalf("pending after one was seen: %+v", pending)
	}
	if chats, _ := s.PendingChats(); len(chats) != 1 {
		t.Errorf("pending chats: %v", chats)
	}
	s.SetState(anna, nil, Reported)
	if chats, _ := s.PendingChats(); len(chats) != 0 {
		t.Errorf("pending chats after reporting: %v", chats)
	}
	// A message that was seen is never set back by a later report.
	if m, _ := s.Message(anna, "NEW1"); m.State != Seen {
		t.Errorf("state of NEW1: %d", m.State)
	}
}

func TestFindChats(t *testing.T) {
	s, err := Open(t.TempDir(), keyA)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.NoteChat(anna, "direct", "Anna Beispiel")
	s.NoteChat("120363000000000001@g.us", "group", "Familie 100%")
	s.TouchChat(anna, t0, true)
	for query, want := range map[string]int{"anna": 1, "ANNA": 1, "4917011": 1, "famil": 1, "100%": 1, "%": 1, "_": 0, "zzz": 0} {
		got, err := s.FindChats(query, 10)
		if err != nil || len(got) != want {
			t.Errorf("FindChats(%q) = %d (%v), want %d", query, len(got), err, want)
		}
	}
	c, ok := s.Chat(anna)
	if !ok || c.LastIncomingAt.IsZero() || !c.LastOutgoingAt.IsZero() {
		t.Errorf("chat times: %+v", c)
	}
}
