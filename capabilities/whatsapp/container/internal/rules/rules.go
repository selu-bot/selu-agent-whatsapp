// Package rules holds the skill's decisions as plain functions: what is
// watched, what is reported, how bursts become one item, where a message
// may be sent, how long a pairing code is good for, and what a stopped link
// tells the person.  Nothing here talks to WhatsApp or to a database.
package rules

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"selu-agent-whatsapp/internal/config"
	"selu-agent-whatsapp/internal/contract"
	"selu-agent-whatsapp/internal/link"
)

// Signals: the kinds of news the skill reports.
const (
	SignalMessage      = "message"       // a message in a direct chat
	SignalGroupMention = "group_mention" // a group message that mentions or answers the person
	SignalNewContact   = "new_contact"   // a first message from a number the person doesn't know
)

// Signals lists every kind.
var Signals = []string{SignalMessage, SignalGroupMention, SignalNewContact}

// ------------------------------------------------------------- watching

// Facts is what is known about a message's chat when the message arrives.
type Facts struct {
	Now               time.Time
	Muted             bool // the person muted the chat in WhatsApp
	Archived          bool // the person archived the chat in WhatsApp
	InAddressBook     bool // the sender is a contact on the phone
	PersonWroteBefore bool // the person has written into this chat before
}

// Verdict is what happens to a message.
type Verdict struct {
	// Keep: the message goes into the store, so the chat can be read.
	Keep bool
	// Signal: the kind it is reported as, "" if it is not reported.
	Signal string
	// Why names the rule that decided, for the log and the tests.
	Why string
}

// Classify decides what happens to a message.
func Classify(m link.Message, f Facts, cfg config.Config) Verdict {
	switch {
	case m.Kind != link.Direct && m.Kind != link.Group:
		// Status, channels, broadcast lists, bots: never watched, never kept.
		return Verdict{Why: "not_a_chat"}
	case m.ViewOnce:
		return Verdict{Why: "view_once"}
	case m.Unreadable:
		return Verdict{Why: "unreadable"}
	case m.Text == "" && m.Media == "":
		return Verdict{Why: "empty"}
	case m.FromMe:
		return Verdict{Keep: true, Why: "own"}
	case m.History:
		return Verdict{Keep: m.Kind == link.Direct || cfg.StoreGroupMessages, Why: "history"}
	}
	old := !m.Time.IsZero() && f.Now.Sub(m.Time) > cfg.ReportMaxAge
	if m.Kind == link.Group {
		addressed := m.MentionsMe || m.RepliesToMe
		switch {
		case !addressed:
			return Verdict{Keep: cfg.StoreGroupMessages, Why: "group_not_addressed"}
		case f.Muted:
			return Verdict{Keep: true, Why: "muted"}
		case f.Archived:
			return Verdict{Keep: true, Why: "archived"}
		case old:
			return Verdict{Keep: true, Why: "old"}
		}
		return Verdict{Keep: true, Signal: SignalGroupMention, Why: "group_addressed"}
	}
	switch {
	case f.Muted:
		return Verdict{Keep: true, Why: "muted"}
	case f.Archived:
		return Verdict{Keep: true, Why: "archived"}
	case old:
		return Verdict{Keep: true, Why: "old"}
	case !f.InAddressBook && !f.PersonWroteBefore:
		return Verdict{Keep: true, Signal: SignalNewContact, Why: "unknown_sender"}
	}
	return Verdict{Keep: true, Signal: SignalMessage, Why: "direct"}
}

// Excerpt shortens a text to at most n characters on one line.
func Excerpt(text string, n int) string {
	text = strings.Join(strings.FieldsFunc(text, unicode.IsSpace), " ")
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	if n < 1 {
		return ""
	}
	return strings.TrimRight(string(runes[:n-1]), " ") + "…"
}

// Shown is the text of a message as an item or a read tool shows it: the
// text, or a word for what it is when it has none.
func Shown(text, media string) string {
	if text != "" || media == "" {
		return text
	}
	return "[" + media + "]"
}

// ----------------------------------------------------------- coalescing

// Coalescer turns a burst of messages in one chat into one report: a chat
// is due once it has been quiet for a while, and at the latest a fixed time
// after its first waiting message.
type Coalescer struct {
	quiet, max time.Duration
	chats      map[string]*burst
}

type burst struct{ first, last time.Time }

// NewCoalescer returns a Coalescer.
func NewCoalescer(quiet, max time.Duration) *Coalescer {
	return &Coalescer{quiet: quiet, max: max, chats: map[string]*burst{}}
}

// Add notes that a message for a chat is waiting since now.
func (c *Coalescer) Add(chat string, now time.Time) {
	if b, ok := c.chats[chat]; ok {
		b.last = now
		return
	}
	c.chats[chat] = &burst{first: now, last: now}
}

// Drop forgets a chat: nothing of it waits any more.
func (c *Coalescer) Drop(chat string) { delete(c.chats, chat) }

// Waiting reports whether a chat has a burst waiting.
func (c *Coalescer) Waiting(chat string) bool { _, ok := c.chats[chat]; return ok }

// Due returns the chats whose burst is over and forgets them.
func (c *Coalescer) Due(now time.Time) []string {
	var due []string
	for chat, b := range c.chats {
		if now.Sub(b.last) >= c.quiet || now.Sub(b.first) >= c.max {
			due = append(due, chat)
			delete(c.chats, chat)
		}
	}
	return due
}

// -------------------------------------------------------------- sending

// Ref names one message: its chat and its id.  The chat is part of the
// name, so a reference can never be read as a message of another chat.
func Ref(chat, id string) string { return chat + "/" + id }

// ParseRef splits a Ref.
func ParseRef(ref string) (chat, id string, ok bool) {
	i := strings.LastIndexByte(ref, '/')
	if i <= 0 || i == len(ref)-1 {
		return "", "", false
	}
	return ref[:i], ref[i+1:], true
}

// Tools that send.
const (
	ToolSendDirect = "send_message"
	ToolSendGroup  = "send_group_message"
	// The same two for a picture or a file: the same rules, with a text
	// that is optional.
	ToolSendFileDirect = "send_file"
	ToolSendFileGroup  = "send_group_file"
)

// SendsFile reports whether a tool sends a picture or a file.
func SendsFile(tool string) bool { return tool == ToolSendFileDirect || tool == ToolSendFileGroup }

// textToolFor names the text tool for the same kind of chat.
func textToolFor(tool string) string {
	switch tool {
	case ToolSendFileDirect:
		return ToolSendDirect
	case ToolSendFileGroup:
		return ToolSendGroup
	}
	return tool
}

// SendRequest is what a send tool was asked to do.
type SendRequest struct {
	Tool    string // one of the four send tools
	ChatID  string
	ReplyTo string // Ref of the message this answers, optional
	Text    string // the text, or the caption of a file
}

// SendFacts is what is known when a send tool is called.
type SendFacts struct {
	// ReplyFound: the ReplyTo message is in the store.
	ReplyFound bool
	// ReplyFromMe: the ReplyTo message is the person's own.
	ReplyFromMe bool
	// OtherHasWritten: in a direct chat, the other person has written.
	OtherHasWritten bool
	// Group is what the link knows about a group chat; GroupKnown is false
	// if it could not be asked.
	Group      link.GroupFacts
	GroupKnown bool
	// SentLastHour is how many messages the skill sent in the last hour;
	// NextFree is when the oldest of them leaves that hour.
	SentLastHour int
	NextFree     time.Time
}

// CheckSend decides whether a message may be sent.  It returns nil if it
// may, else why not.  It also returns the chat the message goes to.
//
// The rules, in order:
//  1. a reply prepared from a message goes only to that message's chat;
//  2. never into anything that is not a direct chat or a group: no status,
//     no channel, no broadcast list;
//  3. each tool only writes into its own kind of chat, so what was allowed
//     for direct chats can never reach a group;
//  4. a direct chat only if the other person has already written;
//  5. a group only if the person is a member and may write there;
//  6. a handful of messages per hour.
func CheckSend(req SendRequest, f SendFacts, cfg config.Config) (string, *contract.Failure) {
	text := strings.TrimSpace(req.Text)
	if SendsFile(req.Tool) {
		// A picture or a file may go without a word.
		if len([]rune(text)) > cfg.MaxCaptionLen {
			return "", contract.Fail("text_too_long", "The text sent with a picture or a file can be at most %d characters. Nothing was sent.", cfg.MaxCaptionLen)
		}
	} else {
		if text == "" {
			return "", contract.Fail("empty_text", "There is no text to send.")
		}
		if len([]rune(text)) > cfg.MaxTextLen {
			return "", contract.Fail("text_too_long", "The text is longer than %d characters.", cfg.MaxTextLen)
		}
	}
	chat := strings.TrimSpace(req.ChatID)
	if chat == "" {
		return "", contract.Fail("chat_required", "chat_id is required: the id of the chat, as the read tools return it.")
	}
	if req.ReplyTo != "" {
		replyChat, _, ok := ParseRef(req.ReplyTo)
		if !ok {
			return "", contract.Fail("invalid_reply_to", "reply_to is not the reference of a message. Use the \"message\" value of an item or of a read tool.")
		}
		if replyChat != chat {
			return "", contract.Fail("other_chat", "A reply goes only to the chat its message came from. That message is from another chat than chat_id.")
		}
		if !f.ReplyFound {
			return "", contract.Fail("unknown_message", "The message in reply_to is not in the last %d days of this chat.", int(cfg.Window/(24*time.Hour)))
		}
	}
	kind := link.KindOf(chat)
	switch kind {
	case link.Direct, link.Group:
	case link.Status:
		return "", contract.Fail("never_status", "This skill never posts a status.")
	case link.Channel:
		return "", contract.Fail("never_channel", "This skill never writes into channels.")
	case link.Broadcast:
		return "", contract.Fail("never_broadcast", "This skill never writes to broadcast lists.")
	default:
		return "", contract.Fail("unknown_chat", "chat_id is not a chat this skill can write to. Use find_chat or list_chats to get the id.")
	}
	direct, group := ToolSendDirect, ToolSendGroup
	if SendsFile(req.Tool) {
		direct, group = ToolSendFileDirect, ToolSendFileGroup
	}
	switch textToolFor(req.Tool) {
	case ToolSendDirect:
		if kind != link.Direct {
			return "", contract.Fail("not_a_direct_chat", "%s only writes into direct chats. For a group use %s, which always asks first.", direct, group)
		}
		if !f.OtherHasWritten {
			return "", contract.Fail("never_first", "This skill never starts a chat: the other person has not written in this chat yet.")
		}
	case ToolSendGroup:
		if kind != link.Group {
			return "", contract.Fail("not_a_group", "%s only writes into groups. For a direct chat use %s.", group, direct)
		}
		switch {
		case !f.GroupKnown:
			return "", contract.Fail("group_unknown", "WhatsApp could not be asked about this group right now, so nothing was sent. Try again later.")
		case f.Group.Community:
			return "", contract.Fail("not_a_group", "This is a community, not a group chat.")
		case !f.Group.Member:
			return "", contract.Fail("not_a_member", "You are not a member of this group. This skill never joins groups.")
		case f.Group.Announce && !f.Group.IsAdmin:
			return "", contract.Fail("group_read_only", "Only admins may write in this group.")
		}
	default:
		return "", contract.Fail("unknown_tool", "This tool does not send.")
	}
	if f.SentLastHour >= cfg.SendLimitPerHour {
		wait := ""
		if !f.NextFree.IsZero() {
			wait = " The next one is possible at " + contract.Time(f.NextFree) + "."
		}
		return "", contract.Fail("send_limit", "This skill sends at most %d messages an hour, and that many were sent.%s Nothing was sent.", cfg.SendLimitPerHour, wait)
	}
	return chat, nil
}

// SendFailure turns a failure of the link while sending into a plain
// result.  sent reports whether the message may have gone out, in which
// case it must not be sent again without asking.
func SendFailure(err *link.Error) (f *contract.Failure, maybeSent bool) {
	switch err.Code {
	case link.ErrNotWrittenFirst:
		return contract.Fail("not_written_first", "WhatsApp refused the message: it only lets a linked device write to someone who has written to you first (error 463). Nothing was sent."), false
	case link.ErrRateLimited:
		return contract.Fail("whatsapp_rate_limit", "WhatsApp says too many messages were sent. Nothing was sent. Do not try again for a while."), false
	case link.ErrUnknownDelivery:
		return contract.Fail("unknown_delivery", "WhatsApp did not confirm the message. It may or may not have been sent. Do not send it again without asking; look into the chat first."), true
	case link.ErrNotConnected:
		return contract.Fail("whatsapp_unreachable", "WhatsApp could not be reached. Nothing was sent. Try again later."), false
	case link.ErrGroupUnreachable:
		return contract.Fail("group_unknown", "WhatsApp could not be asked about this group right now, so nothing was sent."), false
	case link.ErrUploadFailed:
		return contract.Fail("upload_failed", "The file could not be handed to WhatsApp. Nothing was sent. Try again later."), false
	}
	return contract.Fail("whatsapp_refused", "WhatsApp refused the message (%s). Nothing was sent.", err.Detail), false
}

// -------------------------------------------------------------- pairing

// Pairing is the state of one attempt to link by pairing code.
type Pairing struct {
	// Login numbers the login connection the code belongs to, for the
	// log: every new connection gets the next number.
	Login int
	Phone string
	Code  string
	// OpenedAt is when the login connection was opened.  WhatsApp closes
	// it after a fixed time whatever codes were asked for in between, so
	// every code on it ends at the same moment.
	OpenedAt  time.Time
	ExpiresAt time.Time
	// Closed is set when WhatsApp closed the login connection.
	Closed bool
	// HungUp is set once the skill itself closed the login connection of a
	// code that ran out.
	HungUp bool
	// Entered is when what the person typed on the phone last reached the
	// skill for the code shown; zero while nothing came.
	Entered time.Time
	// Heard is set once anything came from the phone for this attempt: a
	// code that was typed, or the phone asking for another one.  WhatsApp
	// only passes those on for the account the number belongs to, so the
	// number is that account's.
	Heard bool
	// Renewed counts the codes the phone asked to have replaced.
	Renewed int
}

// NewPairing starts an attempt on a login connection opened at openedAt.
func NewPairing(phone, code string, openedAt time.Time, ttl time.Duration) *Pairing {
	return &Pairing{Phone: phone, Code: code, OpenedAt: openedAt, ExpiresAt: openedAt.Add(ttl)}
}

// Open reports whether the login connection of the attempt is, as far as
// the skill knows, still open: neither WhatsApp nor the skill closed it.
func (p *Pairing) Open() bool {
	return p != nil && !p.Closed && !p.HungUp
}

// Expired reports whether the code can no longer be used.
func (p *Pairing) Expired(now time.Time) bool {
	return p == nil || p.Closed || !now.Before(p.ExpiresAt)
}

// MinCodeLife is the least time a code must still have for it to be worth
// showing: typing it takes a moment.
const MinCodeLife = 45 * time.Second

// What to do when a code is asked for.
const (
	PairStart = "start" // open a new login connection and get a code
	PairReuse = "reuse" // show the code there is
)

// NextCode decides what to do when the person asks for a code for phone.
// A code that is still good for a while is shown again; in every other
// case a new login connection gives a fresh code with the full time.
func (p *Pairing) NextCode(phone string, now time.Time) string {
	if p == nil || p.Expired(now) || p.Phone != phone || p.ExpiresAt.Sub(now) < MinCodeLife {
		return PairStart
	}
	return PairReuse
}

// ---------------------------------------------------------------- state

// StopWords is what the person is told when the link stopped.  Each
// sentence fits the 300 characters the server shows.
func StopWords(reason link.StopReason, until time.Time) *contract.Words {
	switch reason {
	case link.LoggedOut:
		return contract.W(
			"WhatsApp is no longer linked: the linked device was removed on the phone. Link WhatsApp again to go on.",
			"WhatsApp ist nicht mehr verbunden: Das verknüpfte Gerät wurde auf dem Handy entfernt. Verbinde WhatsApp neu, um weiterzumachen.")
	case link.PhoneGone:
		return contract.W(
			"WhatsApp is no longer linked: the phone was logged out of WhatsApp or the account moved to another phone. Link WhatsApp again to go on.",
			"WhatsApp ist nicht mehr verbunden: Das Handy wurde bei WhatsApp abgemeldet oder das Konto ist auf ein anderes Handy umgezogen. Verbinde WhatsApp neu, um weiterzumachen.")
	case link.Banned:
		return contract.W(
			"WhatsApp has banned this account. The skill has stopped and will not try again. Open WhatsApp on the phone to see what it says.",
			"WhatsApp hat dieses Konto gesperrt. Der Skill hat aufgehört und versucht es nicht noch einmal. Öffne WhatsApp auf dem Handy, um zu sehen, was dort steht.")
	case link.TempBanned:
		if until.IsZero() {
			return contract.W(
				"WhatsApp has temporarily banned this account. The skill has stopped and will not try again by itself. Link WhatsApp again once the ban is over.",
				"WhatsApp hat dieses Konto vorübergehend gesperrt. Der Skill hat aufgehört und versucht es nicht von selbst noch einmal. Verbinde WhatsApp neu, sobald die Sperre vorbei ist.")
		}
		return contract.W(
			fmt.Sprintf("WhatsApp has temporarily banned this account until %s. The skill has stopped and will not try again by itself. Link WhatsApp again once the ban is over.", contract.Time(until)),
			fmt.Sprintf("WhatsApp hat dieses Konto bis %s vorübergehend gesperrt. Der Skill hat aufgehört und versucht es nicht von selbst noch einmal. Verbinde WhatsApp neu, sobald die Sperre vorbei ist.", contract.Time(until)))
	case link.Replaced:
		return contract.W(
			"Another program is using this WhatsApp link, so the skill has stopped. Link WhatsApp again to go on.",
			"Ein anderes Programm benutzt diese WhatsApp-Verbindung, deshalb hat der Skill aufgehört. Verbinde WhatsApp neu, um weiterzumachen.")
	case link.Outdated:
		return contract.W(
			"WhatsApp no longer accepts this version of the skill. It needs an update before it can connect again.",
			"WhatsApp nimmt diese Version des Skills nicht mehr an. Er braucht ein Update, bevor er sich wieder verbinden kann.")
	case link.Refused:
		return contract.W(
			"WhatsApp refused the connection. The skill has stopped and will not try again by itself. Link WhatsApp again to go on.",
			"WhatsApp hat die Verbindung abgelehnt. Der Skill hat aufgehört und versucht es nicht von selbst noch einmal. Verbinde WhatsApp neu, um weiterzumachen.")
	}
	return contract.W(
		"WhatsApp is not linked. Link WhatsApp to go on.",
		"WhatsApp ist nicht verbunden. Verbinde WhatsApp, um weiterzumachen.")
}

// Gone is the result of a call that finds the link stopped: the reason in
// the server's words and the sentence for the person.  A temporary ban
// that is still running is a pause with its end; once it is over the
// person is asked to link again, because a stopped link is only ever taken
// up again when the person says so.
func Gone(reason link.StopReason, until, now time.Time) *contract.Gone {
	g := &contract.Gone{Reason: contract.GoneOther, Text: StopWords(reason, until)}
	switch reason {
	case link.LoggedOut:
		g.Reason = contract.GoneRemoved
	case link.PhoneGone:
		g.Reason = contract.GoneLoggedOut
	case link.Banned:
		g.Reason = contract.GoneBanned
	case link.TempBanned:
		g.Reason = contract.GoneTempBanned
		if !until.IsZero() && now.Before(until) {
			g.Until = until
		}
	}
	return g
}

// WipesContent reports whether a stop also removes the stored messages:
// whenever the link itself is gone, what it read goes with it.
func WipesContent(reason link.StopReason) bool {
	switch reason {
	case link.LoggedOut, link.PhoneGone, link.Banned, link.Unlinked:
		return true
	}
	return false
}
