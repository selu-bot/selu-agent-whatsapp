// Package linktest is a stand-in for the WhatsApp link: it records what
// the skill asks of it and answers as it is told.  Nothing in it talks to
// a network.
package linktest

import (
	"context"
	"fmt"
	"sync"
	"time"

	"selu-agent-whatsapp/internal/link"
)

// SentMessage is one call of SendText.
type SentMessage struct {
	Chat, Text string
	Quote      *link.Quote
}

// SentFile is one call of SendFile.
type SentFile struct {
	Chat  string
	File  link.File
	Quote *link.Quote
}

// Fake implements link.Link.
type Fake struct {
	mu      sync.Mutex
	handler func(any)

	IsLinked    bool
	IsConnected bool
	Number      string

	// What the phone knows.
	Muted, Archived map[string]bool
	AddressBook     map[string]string // id → name
	PushNames       map[string]string
	Groups          map[string]link.GroupFacts
	GroupErr        error

	// What the next calls answer.
	ConnectErr   error
	ConnectHangs time.Duration // Connect takes this long to fail
	SendErr      error
	RevokeErr    error
	PairErr      error
	PairHangs    bool // PairingCode does not answer before its context ends
	UnlinkErr    error
	Codes        []string // pairing codes handed out in order

	// What was asked.
	Connects     int
	Disconnects  int
	PairCalls    []string // "phone|device|fresh"
	Sent         []SentMessage
	Files        []SentFile
	Revoked      []string // "chat/id"
	Unlinks      int
	GroupLookups int
	nextID       int
}

var _ link.Link = (*Fake)(nil)

// New returns a linked, not yet connected fake.
func New() *Fake {
	return &Fake{
		IsLinked: true, Number: "+491700000000",
		Muted: map[string]bool{}, Archived: map[string]bool{},
		AddressBook: map[string]string{}, PushNames: map[string]string{},
		Groups: map[string]link.GroupFacts{},
	}
}

// Set changes the fake while the skill may be using it.
func (f *Fake) Set(change func(f *Fake)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

// Stats is what was asked of the fake so far.
type Stats struct {
	Connects, Disconnects, Unlinks, GroupLookups int
	PairCalls                                    []string
	Sent                                         []SentMessage
	Revoked                                      []string
}

// Stats returns what was asked of the fake so far.
func (f *Fake) Stats() Stats {
	f.mu.Lock()
	defer f.mu.Unlock()
	return Stats{
		Connects: f.Connects, Disconnects: f.Disconnects, Unlinks: f.Unlinks, GroupLookups: f.GroupLookups,
		PairCalls: append([]string(nil), f.PairCalls...),
		Sent:      append([]SentMessage(nil), f.Sent...),
		Revoked:   append([]string(nil), f.Revoked...),
	}
}

// Emit hands an event to the skill, as the link would.
func (f *Fake) Emit(ev any) {
	f.mu.Lock()
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		h(ev)
	}
}

func (f *Fake) SetHandler(h func(any)) { f.mu.Lock(); f.handler = h; f.mu.Unlock() }

func (f *Fake) Linked() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.IsLinked }

func (f *Fake) Account() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.IsLinked {
		return ""
	}
	return f.Number
}

func (f *Fake) Connected() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.IsConnected }

func (f *Fake) Connect(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Connects++
	if f.ConnectHangs > 0 {
		hang := f.ConnectHangs
		f.mu.Unlock()
		time.Sleep(hang)
		f.mu.Lock()
		return &link.Error{Code: link.ErrNotConnected, Detail: "dial timed out"}
	}
	if f.ConnectErr != nil {
		return f.ConnectErr
	}
	if f.IsLinked {
		f.IsConnected = true
	}
	return nil
}

func (f *Fake) Disconnect() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Disconnects++
	f.IsConnected = false
}

func (f *Fake) PairingCode(ctx context.Context, phone, deviceName string, fresh bool) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.PairCalls = append(f.PairCalls, fmt.Sprintf("%s|%s|%v", phone, deviceName, fresh))
	if f.PairHangs {
		f.mu.Unlock()
		// A network that hangs outlasts the caller's patience.
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		f.mu.Lock()
		return "", &link.Error{Code: link.ErrNotConnected, Detail: "no login offer in time"}
	}
	if f.PairErr != nil {
		return "", f.PairErr
	}
	if len(f.Codes) == 0 {
		return "AAAA-BBBB", nil
	}
	code := f.Codes[0]
	f.Codes = f.Codes[1:]
	return code, nil
}

func (f *Fake) Unlink(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Unlinks++
	f.IsLinked, f.IsConnected = false, false
	if f.UnlinkErr != nil {
		return false, f.UnlinkErr
	}
	return true, nil
}

func (f *Fake) SendText(_ context.Context, chat, text string, quote *link.Quote) (link.Sent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SendErr != nil {
		return link.Sent{}, f.SendErr
	}
	f.Sent = append(f.Sent, SentMessage{Chat: chat, Text: text, Quote: quote})
	f.nextID++
	return link.Sent{ID: fmt.Sprintf("SENT%d", f.nextID), Time: time.Time{}}, nil
}

func (f *Fake) SendFile(_ context.Context, chat string, file link.File, quote *link.Quote) (link.Sent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SendErr != nil {
		return link.Sent{}, f.SendErr
	}
	f.Files = append(f.Files, SentFile{Chat: chat, File: file, Quote: quote})
	f.nextID++
	return link.Sent{ID: fmt.Sprintf("SENT%d", f.nextID), Time: time.Time{}}, nil
}

func (f *Fake) Revoke(_ context.Context, chat, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.RevokeErr != nil {
		return f.RevokeErr
	}
	f.Revoked = append(f.Revoked, chat+"/"+id)
	return nil
}

func (f *Fake) ChatState(_ context.Context, chat string) (bool, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Muted[chat], f.Archived[chat]
}

func (f *Fake) Contact(_ context.Context, id string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name, ok := f.AddressBook[id]; ok {
		return name, true
	}
	return f.PushNames[id], false
}

func (f *Fake) Group(_ context.Context, chat string) (link.GroupFacts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.GroupLookups++
	if f.GroupErr != nil {
		return link.GroupFacts{}, f.GroupErr
	}
	return f.Groups[chat], nil
}
