// Package link describes the WhatsApp link the way the rest of the skill
// sees it: plain values and one interface, with nothing of the library in
// it.  Package wa implements it on whatsmeow; the tests implement it with a
// fake.
package link

import (
	"context"
	"regexp"
	"strings"
	"time"
)

// ChatKind says what sort of chat an id names.
type ChatKind string

const (
	Direct    ChatKind = "direct"
	Group     ChatKind = "group"
	Status    ChatKind = "status"    // status updates ("stories")
	Channel   ChatKind = "channel"   // newsletters
	Broadcast ChatKind = "broadcast" // broadcast lists
	Other     ChatKind = "other"     // bots, Meta AI, anything unknown
)

// KindOf reads the kind of a chat from its id.
func KindOf(chatID string) ChatKind {
	at := strings.LastIndexByte(chatID, '@')
	if at <= 0 {
		return Other
	}
	user, server := chatID[:at], chatID[at+1:]
	switch server {
	case "s.whatsapp.net", "lid":
		if strings.ContainsAny(user, ":.") {
			return Other // a device, not a chat
		}
		return Direct
	case "g.us":
		return Group
	case "broadcast":
		if user == "status" {
			return Status
		}
		return Broadcast
	case "newsletter":
		return Channel
	}
	return Other
}

// Number returns "+49170…" for a direct chat id in phone number form, else
// "".
func Number(chatID string) string {
	user, ok := strings.CutSuffix(chatID, "@s.whatsapp.net")
	if !ok || user == "" {
		return ""
	}
	return "+" + user
}

// Message is one message as the link saw it.
type Message struct {
	ID   string
	Chat string // canonical chat id: phone number form where known
	Kind ChatKind

	Sender     string // id of who wrote it; in a direct chat the chat itself or the person
	SenderName string // the name the sender gave themselves; untrusted
	FromMe     bool
	Time       time.Time

	Text  string // text or caption; untrusted
	Media string // "", "image", "video", "audio", "document", "sticker", "location", "contact", "poll", "other"

	ViewOnce    bool
	MentionsMe  bool
	RepliesToMe bool
	QuotedID    string

	// Edit is true when this replaces the text of the message with this ID.
	Edit bool
	// RevokeOf names a message this one deletes for everyone.
	RevokeOf string
	// History is true for messages that arrived as history when linking,
	// not as they happened.
	History bool
	// Unreadable is true for a message that could not be decrypted.
	Unreadable bool
}

// StopReason says why the link stopped for good.
type StopReason string

const (
	LoggedOut    StopReason = "logged_out"  // the linked device was removed
	PhoneGone    StopReason = "phone_gone"  // the phone itself was logged out or replaced
	Banned       StopReason = "banned"      // WhatsApp banned the account
	TempBanned   StopReason = "temp_banned" // banned until a time
	Replaced     StopReason = "replaced"    // another connection uses this link
	Outdated     StopReason = "outdated"    // WhatsApp refuses this version of the library
	Refused      StopReason = "refused"     // WhatsApp refused the connection for an unknown reason
	Unlinked     StopReason = "unlinked"    // the person unlinked through the skill
	NeverStopped StopReason = ""
)

// Events the link reports.  A handler gets them one at a time, in order.
type (
	// EvMessage is a message, incoming or the person's own from another
	// device.
	EvMessage struct{ Message Message }
	// EvHistory is a batch of old messages with the names of their chats.
	EvHistory struct {
		Messages []Message
		Names    map[string]string
	}
	// EvRead says the person read these messages on another device.
	EvRead struct {
		Chat string
		IDs  []string
		Time time.Time
	}
	// EvChatRead says the person marked a whole chat as read.
	EvChatRead struct{ Chat string }
	// EvChatName carries the name of a chat or contact.
	EvChatName struct{ Chat, Name string }
	// EvConnected says the link is up and logged in.
	EvConnected struct{}
	// EvDisconnected says the connection dropped; the link reconnects.
	EvDisconnected struct{}
	// EvPaired says the phone accepted the pairing code.
	EvPaired struct{ Account string }
	// EvPairCodeRefresh says the phone asked for a fresh code.
	EvPairCodeRefresh struct{ Manual bool }
	// EvPasskeyRequired says WhatsApp wants a passkey to finish linking.
	EvPasskeyRequired struct{}
	// EvPairCodeEntered says the code the person typed on the phone
	// reached the login connection.  Stage is WhatsApp's word for the
	// step of the exchange.  It says nothing yet about whether linking
	// will complete.
	EvPairCodeEntered struct{ Stage string }
	// EvPairFailed says linking failed after the code was accepted.
	// Passkey is true when it failed in the passkey step.  Detail is for
	// the log and holds nothing personal.
	EvPairFailed struct {
		Detail  string
		Passkey bool
	}
	// EvPairingClosed says WhatsApp closed the login connection before the
	// code was used.
	EvPairingClosed struct{}
	// EvLoginSignal says WhatsApp sent something on the login connection
	// that ends or refuses it: Kind is "stream_error" or "failure", Code
	// WhatsApp's own code for it.  It is for the log only.
	EvLoginSignal struct{ Kind, Code string }
	// EvStopped says the link stopped and must not be retried.
	EvStopped struct {
		Reason StopReason
		Until  time.Time // for TempBanned, when known
		Detail string
	}
)

// Quote makes a sent message a reply to another one.
type Quote struct {
	ID     string
	Sender string
	Text   string
}

// Sent is what the link knows about a message it sent.
type Sent struct {
	ID   string
	Time time.Time
}

// How a file goes out.
const (
	FilePicture  = "picture"  // shown in the chat as a picture
	FileDocument = "document" // a file the other side opens or saves
)

// File is a picture or a file to send.
type File struct {
	Kind     string // FilePicture or FileDocument
	Data     []byte
	MimeType string
	Name     string // the file's name; shown for a document
	Caption  string // text shown with it, optional
	// For a picture: its size and a small JPEG preview, where known.
	Width, Height int
	Thumbnail     []byte
}

// Error is a failure of the link with a stable code.  Detail is for the
// log: it never holds a phone number, a pairing code or a name.
type Error struct {
	Code   string
	Detail string
	// Status is the status WhatsApp answered a request with (400, 429,
	// …), where it answered with one.
	Status int
}

func (e *Error) Error() string { return "whatsapp: " + e.Code + ": " + e.Detail }

// Codes of an Error.
const (
	ErrNotConnected     = "not_connected"
	ErrNotWrittenFirst  = "not_written_first" // WhatsApp's 463: the other side never wrote
	ErrRateLimited      = "rate_limited"
	ErrUnknownDelivery  = "unknown_delivery" // sent, no answer: may or may not have arrived
	ErrRefused          = "refused"          // WhatsApp answered with another error
	ErrPhoneInvalid     = "phone_invalid"
	ErrPairingUnready   = "pairing_unready"
	ErrNoLoginOffer     = "no_login_offer"    // the login connection opened but WhatsApp offered no login
	ErrNoAnswer         = "no_answer"         // a request was sent and not answered in time
	ErrConnectionLost   = "connection_lost"   // the connection dropped while a request was open
	ErrUnexpectedAnswer = "unexpected_answer" // WhatsApp answered in a form the library does not know
	ErrNotLinked        = "not_linked"
	ErrRevokeTooLate    = "revoke_too_late"
	ErrGroupUnreachable = "group_unreachable"
	ErrUploadFailed     = "upload_failed" // the file did not reach WhatsApp; no message was sent
)

// Scrub makes a text of the library fit for the log: every run of five or
// more digits is replaced, so that no phone number survives in it, and it
// is cut to a length a log line can take.
func Scrub(text string) string {
	cut := []rune(longDigits.ReplaceAllString(text, "#"))
	if len(cut) > 120 {
		cut = cut[:120]
	}
	return string(cut)
}

var longDigits = regexp.MustCompile(`[0-9]{5,}`)

// GroupFacts is what the link knows about a group.
type GroupFacts struct {
	Name      string
	Member    bool // the person is a member
	Announce  bool // only admins may write
	IsAdmin   bool
	Community bool // the top of a community, not a chat
}

// Link is one WhatsApp account's linked device.
type Link interface {
	// SetHandler sets who gets the events.  Called once, before Connect.
	SetHandler(func(any))
	// Linked reports whether the store holds a paired device.
	Linked() bool
	// Account is the linked phone number as "+49…", or "".
	Account() string
	// Connected reports whether the connection is up and logged in.
	Connected() bool
	// Connect opens the connection.  It never marks the account online.
	Connect(ctx context.Context) error
	// Disconnect closes the connection and keeps the link.
	Disconnect()
	// PairingCode opens a login connection if there is none and asks for a
	// pairing code for the phone number.  fresh asks for another code on
	// the connection that is already open.
	PairingCode(ctx context.Context, phone, deviceName string, fresh bool) (string, error)
	// Unlink removes the linked device at WhatsApp and the keys locally.
	// remote reports whether WhatsApp confirmed the removal.
	Unlink(ctx context.Context) (remote bool, err error)
	// SendText sends a text into a chat.
	SendText(ctx context.Context, chat, text string, quote *Quote) (Sent, error)
	// SendFile hands a picture or a file to WhatsApp and sends it into a
	// chat.  An ErrUploadFailed means no message went out.
	SendFile(ctx context.Context, chat string, file File, quote *Quote) (Sent, error)
	// Revoke deletes one of the person's own messages for everyone.
	Revoke(ctx context.Context, chat, id string) error
	// ChatState reports whether the person muted or archived the chat.
	ChatState(ctx context.Context, chat string) (muted, archived bool)
	// Contact returns the best name for a person and whether they are in
	// the phone's address book.
	Contact(ctx context.Context, id string) (name string, inAddressBook bool)
	// Group returns what is known about a group.
	Group(ctx context.Context, chat string) (GroupFacts, error)
}
