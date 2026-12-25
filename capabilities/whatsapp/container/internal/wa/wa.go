// Package wa is the link on whatsmeow.  It is the only package that knows
// the library.
//
// What it never does, because the skill must not: mark the account as
// online, mark anything as read, show typing, post a status, forward,
// join a group, or start a chat.  The library calls for those are not used
// anywhere in this skill; a test checks that.
package wa

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	"selu-agent-whatsapp/internal/link"
)

// Link implements link.Link on whatsmeow.
type Link struct {
	container *sqlstore.Container
	log       waLog.Logger
	watch     *loginWatch

	mu      sync.Mutex
	cli     *whatsmeow.Client
	handler func(any)
	ready   chan struct{} // closed when the login connection can take a pairing request
	groups  map[string]groupEntry
}

type groupEntry struct {
	facts link.GroupFacts
	at    time.Time
}

var _ link.Link = (*Link)(nil)

// New opens the library's tables in db and loads the linked device, if
// there is one.
func New(ctx context.Context, db *sql.DB, dialect, deviceName string) (*Link, error) {
	watch := &loginWatch{}
	log := newLog(watch)
	container := sqlstore.NewWithDB(db, dialect, log)
	if err := container.Upgrade(ctx); err != nil {
		return nil, fmt.Errorf("session tables: %w", err)
	}
	setDeviceProps(deviceName)
	l := &Link{container: container, log: log, watch: watch, groups: map[string]groupEntry{}}
	watch.seen = func(ev any) { go l.emit(ev) }
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		return nil, fmt.Errorf("device: %w", err)
	}
	l.use(device)
	return l, nil
}

// setDeviceProps makes the link present itself as the browser its name
// says, and asks for no more history than the skill keeps.
func setDeviceProps(deviceName string) {
	browser, system := splitDeviceName(deviceName)
	store.DeviceProps.Os = proto.String(system)
	store.DeviceProps.PlatformType = platformType(browser).Enum()
	store.DeviceProps.RequireFullSync = proto.Bool(false)
	if cfg := store.DeviceProps.HistorySyncConfig; cfg != nil {
		cfg.FullSyncDaysLimit = proto.Uint32(30)
		cfg.RecentSyncDaysLimit = proto.Uint32(30)
		cfg.FullSyncSizeMbLimit = proto.Uint32(32)
		cfg.StorageQuotaMb = proto.Uint32(64)
	}
}

// splitDeviceName splits "Chrome (Linux)" into browser and system.
func splitDeviceName(name string) (browser, system string) {
	browser, rest, ok := strings.Cut(name, " (")
	if !ok {
		return strings.TrimSpace(name), ""
	}
	return strings.TrimSpace(browser), strings.TrimSuffix(strings.TrimSpace(rest), ")")
}

func platformType(browser string) waCompanionReg.DeviceProps_PlatformType {
	switch strings.ToLower(browser) {
	case "chrome":
		return waCompanionReg.DeviceProps_CHROME
	case "firefox":
		return waCompanionReg.DeviceProps_FIREFOX
	case "safari":
		return waCompanionReg.DeviceProps_SAFARI
	case "edge":
		return waCompanionReg.DeviceProps_EDGE
	case "opera":
		return waCompanionReg.DeviceProps_OPERA
	}
	return waCompanionReg.DeviceProps_CHROME
}

func pairClientType(browser string) whatsmeow.PairClientType {
	switch strings.ToLower(browser) {
	case "firefox":
		return whatsmeow.PairClientFirefox
	case "safari":
		return whatsmeow.PairClientSafari
	case "edge":
		return whatsmeow.PairClientEdge
	case "opera":
		return whatsmeow.PairClientOpera
	}
	return whatsmeow.PairClientChrome
}

// use makes a client for a device.  Called with l.mu held or before the
// link is shared.
func (l *Link) use(device *store.Device) {
	cli := whatsmeow.NewClient(device, l.log)
	cli.EnableAutoReconnect = true
	cli.AddEventHandler(func(evt any) { l.onEvent(cli, evt) })
	l.cli = cli
	// Only a login connection is listened in on, never a linked one.
	l.watch.on.Store(device == nil || device.ID == nil)
	l.ready = make(chan struct{})
}

func (l *Link) client() *whatsmeow.Client {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cli
}

// SetHandler sets who gets the events.
func (l *Link) SetHandler(h func(any)) {
	l.mu.Lock()
	l.handler = h
	l.mu.Unlock()
}

func (l *Link) emit(ev any) {
	l.mu.Lock()
	h := l.handler
	l.mu.Unlock()
	if h != nil {
		h(ev)
	}
}

// Linked reports whether the store holds a paired device.
func (l *Link) Linked() bool {
	cli := l.client()
	return cli.Store != nil && cli.Store.ID != nil && !cli.Store.Deleted
}

// Account is the linked number.
func (l *Link) Account() string {
	cli := l.client()
	if cli.Store == nil || cli.Store.ID == nil {
		return ""
	}
	return "+" + cli.Store.ID.User
}

// Connected reports whether the connection is up and logged in.
func (l *Link) Connected() bool {
	cli := l.client()
	return cli.IsConnected() && cli.IsLoggedIn()
}

// Connect opens the connection.  The library reconnects by itself after a
// drop and WhatsApp replays what was missed.  Nothing here marks the
// account online.
func (l *Link) Connect(ctx context.Context) error {
	cli := l.client()
	if cli.IsConnected() {
		return nil
	}
	// A link that was stopped is only connected again because the person
	// asked; from then on a dropped connection is repaired again.
	cli.EnableAutoReconnect = true
	err := cli.Connect()
	if errors.Is(err, whatsmeow.ErrAlreadyConnected) {
		return nil
	}
	return err
}

// Disconnect closes the connection and keeps the link.
func (l *Link) Disconnect() {
	l.client().Disconnect()
}

// PairingCode asks for a pairing code.
func (l *Link) PairingCode(ctx context.Context, phone, deviceName string, fresh bool) (string, error) {
	browser, _ := splitDeviceName(deviceName)
	if fresh {
		cli := l.client()
		if !cli.IsConnected() {
			return "", &link.Error{Code: link.ErrPairingUnready, Detail: "no login connection"}
		}
		code, err := cli.PairPhone(ctx, phone, false, pairClientType(browser), deviceName)
		return code, pairError(err)
	}
	// Every attempt starts with new keys on a new connection.
	l.mu.Lock()
	old := l.cli
	if old.Store != nil && old.Store.ID != nil && !old.Store.Deleted {
		l.mu.Unlock()
		return "", &link.Error{Code: link.ErrPairingUnready, Detail: "already linked"}
	}
	l.mu.Unlock()
	old.Disconnect()
	l.mu.Lock()
	l.use(l.container.NewDevice())
	cli, ready := l.cli, l.ready
	l.mu.Unlock()

	if err := cli.Connect(); err != nil {
		return "", &link.Error{Code: link.ErrNotConnected, Detail: link.Scrub(err.Error())}
	}
	// The connection can take the request once WhatsApp has sent its first
	// login offer (the QR codes, which are not used).
	select {
	case <-ready:
	case <-ctx.Done():
		cli.Disconnect()
		return "", &link.Error{Code: link.ErrNoLoginOffer, Detail: "no login offer in time"}
	case <-time.After(30 * time.Second):
		cli.Disconnect()
		return "", &link.Error{Code: link.ErrNoLoginOffer, Detail: "no login offer in time"}
	}
	code, err := cli.PairPhone(ctx, phone, true, pairClientType(browser), deviceName)
	if err != nil {
		cli.Disconnect()
	}
	return code, pairError(err)
}

// pairError says what went wrong with a request for a pairing code, as far
// as the library tells.  WhatsApp answers a request it refuses with a
// status and one word ("bad-request"); it does not say what about the
// request it refused.  The library's note that a 400 means the name of the
// link was not accepted is one cause of several, so a 400 is passed on as
// what it is.  Nothing of the error's own text is kept where it could quote
// the request: that holds the phone number.
func pairError(err error) error {
	if err == nil {
		return nil
	}
	var iq *whatsmeow.IQError
	var missing *whatsmeow.ElementMissingError
	var dropped *whatsmeow.DisconnectedError
	switch {
	case errors.Is(err, whatsmeow.ErrPhoneNumberTooShort), errors.Is(err, whatsmeow.ErrPhoneNumberIsNotInternational):
		return &link.Error{Code: link.ErrPhoneInvalid, Detail: "refused by the library"}
	case errors.As(err, &iq) && iq.Code == 429:
		return &link.Error{Code: link.ErrRateLimited, Status: 429, Detail: iq.Text}
	case errors.As(err, &iq):
		return &link.Error{Code: link.ErrRefused, Status: iq.Code, Detail: iq.Text}
	case errors.Is(err, whatsmeow.ErrIQTimedOut), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return &link.Error{Code: link.ErrNoAnswer, Detail: "no answer to the request"}
	case errors.Is(err, whatsmeow.ErrNotConnected), errors.As(err, &dropped):
		return &link.Error{Code: link.ErrConnectionLost, Detail: "connection dropped"}
	case errors.As(err, &missing):
		return &link.Error{Code: link.ErrUnexpectedAnswer, Detail: "missing " + missing.Tag}
	}
	return &link.Error{Code: link.ErrUnexpectedAnswer, Detail: link.Scrub(err.Error())}
}

// Unlink removes the linked device at WhatsApp and the keys locally.
func (l *Link) Unlink(ctx context.Context) (bool, error) {
	cli := l.client()
	if cli.Store == nil || cli.Store.ID == nil {
		cli.Disconnect()
		return false, nil
	}
	err := cli.Logout(ctx)
	if err == nil {
		return true, nil
	}
	// WhatsApp could not be told.  The keys go all the same.
	cli.Disconnect()
	if derr := cli.Store.Delete(ctx); derr != nil {
		return false, fmt.Errorf("logout: %v; delete keys: %w", err, derr)
	}
	return false, err
}

// SendText sends a text into a chat.
func (l *Link) SendText(ctx context.Context, chat, text string, quote *link.Quote) (link.Sent, error) {
	cli := l.client()
	to, err := types.ParseJID(chat)
	if err != nil {
		return link.Sent{}, &link.Error{Code: link.ErrRefused, Detail: "not a chat id"}
	}
	msg := &waE2E.Message{Conversation: proto.String(text)}
	if quote != nil {
		ci := &waE2E.ContextInfo{
			StanzaID:      proto.String(quote.ID),
			QuotedMessage: &waE2E.Message{Conversation: proto.String(quote.Text)},
		}
		if quote.Sender != "" {
			ci.Participant = proto.String(quote.Sender)
		}
		msg = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(text), ContextInfo: ci}}
	}
	resp, err := cli.SendMessage(ctx, to, msg)
	if err != nil {
		return link.Sent{}, sendError(err)
	}
	return link.Sent{ID: string(resp.ID), Time: resp.Timestamp}, nil
}

// SendFile hands a picture or a file to WhatsApp, encrypted as every
// attachment is, and sends the message that points to it.  Nothing is
// sent when the file does not get there.
func (l *Link) SendFile(ctx context.Context, chat string, file link.File, quote *link.Quote) (link.Sent, error) {
	cli := l.client()
	to, err := types.ParseJID(chat)
	if err != nil {
		return link.Sent{}, &link.Error{Code: link.ErrRefused, Detail: "not a chat id"}
	}
	if !cli.IsConnected() || !cli.IsLoggedIn() {
		return link.Sent{}, &link.Error{Code: link.ErrNotConnected, Detail: "not connected"}
	}
	kind := whatsmeow.MediaDocument
	if file.Kind == link.FilePicture {
		kind = whatsmeow.MediaImage
	}
	up, err := cli.Upload(ctx, file.Data, kind)
	if err != nil {
		// Only what kind of failure it was: the rest of the text holds the
		// address the file was sent to, with the key for it.
		what, _, _ := strings.Cut(err.Error(), ": ")
		l.log.Warnf("Upload of a file failed: %s", link.Scrub(what))
		return link.Sent{}, &link.Error{Code: link.ErrUploadFailed, Detail: "the file could not be handed to WhatsApp"}
	}
	resp, err := cli.SendMessage(ctx, to, fileMessage(file, up, quote))
	if err != nil {
		return link.Sent{}, sendError(err)
	}
	return link.Sent{ID: string(resp.ID), Time: resp.Timestamp}, nil
}

// fileMessage is the message that points to an uploaded file.
func fileMessage(file link.File, up whatsmeow.UploadResponse, quote *link.Quote) *waE2E.Message {
	var ci *waE2E.ContextInfo
	if quote != nil {
		ci = &waE2E.ContextInfo{
			StanzaID:      proto.String(quote.ID),
			QuotedMessage: &waE2E.Message{Conversation: proto.String(quote.Text)},
		}
		if quote.Sender != "" {
			ci.Participant = proto.String(quote.Sender)
		}
	}
	var caption *string
	if file.Caption != "" {
		caption = proto.String(file.Caption)
	}
	if file.Kind == link.FilePicture {
		img := &waE2E.ImageMessage{
			Caption:       caption,
			Mimetype:      proto.String(file.MimeType),
			URL:           proto.String(up.URL),
			DirectPath:    proto.String(up.DirectPath),
			MediaKey:      up.MediaKey,
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    proto.Uint64(up.FileLength),
			JPEGThumbnail: file.Thumbnail,
			ContextInfo:   ci,
		}
		if file.Width > 0 && file.Height > 0 {
			img.Width, img.Height = proto.Uint32(uint32(file.Width)), proto.Uint32(uint32(file.Height))
		}
		return &waE2E.Message{ImageMessage: img}
	}
	return &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		Caption:       caption,
		Mimetype:      proto.String(file.MimeType),
		FileName:      proto.String(file.Name),
		Title:         proto.String(file.Name),
		URL:           proto.String(up.URL),
		DirectPath:    proto.String(up.DirectPath),
		MediaKey:      up.MediaKey,
		FileEncSHA256: up.FileEncSHA256,
		FileSHA256:    up.FileSHA256,
		FileLength:    proto.Uint64(up.FileLength),
		ContextInfo:   ci,
	}}
}

// sendError turns what the library answers into a link.Error.
func sendError(err error) error {
	var disconnected *whatsmeow.DisconnectedError
	switch {
	case errors.Is(err, whatsmeow.ErrServerReturnedError):
		// "server returned error 463"
		fields := strings.Fields(err.Error())
		code := fields[len(fields)-1]
		switch code {
		case "463":
			return &link.Error{Code: link.ErrNotWrittenFirst, Detail: "error 463"}
		case "429":
			return &link.Error{Code: link.ErrRateLimited, Detail: "error 429"}
		}
		return &link.Error{Code: link.ErrRefused, Detail: "error " + code}
	case errors.Is(err, whatsmeow.ErrMessageTimedOut), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return &link.Error{Code: link.ErrUnknownDelivery, Detail: "no answer"}
	case errors.Is(err, whatsmeow.ErrNotConnected), errors.Is(err, whatsmeow.ErrNotLoggedIn), errors.As(err, &disconnected):
		return &link.Error{Code: link.ErrNotConnected, Detail: "not connected"}
	case errors.Is(err, whatsmeow.ErrIQRateOverLimit):
		return &link.Error{Code: link.ErrRateLimited, Detail: "rate limit"}
	}
	return &link.Error{Code: link.ErrRefused, Detail: "the message could not be prepared"}
}

// Revoke deletes one of the person's own messages for everyone.
func (l *Link) Revoke(ctx context.Context, chat, id string) error {
	cli := l.client()
	to, err := types.ParseJID(chat)
	if err != nil {
		return &link.Error{Code: link.ErrRefused, Detail: "not a chat id"}
	}
	// An empty sender means: the person's own message.  Nobody else's
	// message is ever named here.
	_, err = cli.SendMessage(ctx, to, cli.BuildRevoke(to, types.EmptyJID, types.MessageID(id)))
	if err != nil {
		return sendError(err)
	}
	return nil
}

// both returns a chat's id in the form given and in its other form (phone
// number or opaque id), where WhatsApp has told the pair.
func (l *Link) both(ctx context.Context, cli *whatsmeow.Client, id string) []types.JID {
	jid, err := types.ParseJID(id)
	if err != nil {
		return nil
	}
	out := []types.JID{jid}
	if cli.Store == nil || cli.Store.LIDs == nil {
		return out
	}
	switch jid.Server {
	case types.DefaultUserServer:
		if lid, err := cli.Store.LIDs.GetLIDForPN(ctx, jid); err == nil && !lid.IsEmpty() {
			out = append(out, lid)
		}
	case types.HiddenUserServer:
		if pn, err := cli.Store.LIDs.GetPNForLID(ctx, jid); err == nil && !pn.IsEmpty() {
			out = append(out, pn)
		}
	}
	return out
}

// ChatState reports whether the person muted or archived the chat on
// their phone.  The library keeps both from what the phone syncs.
func (l *Link) ChatState(ctx context.Context, chat string) (muted, archived bool) {
	cli := l.client()
	if cli.Store == nil || cli.Store.ChatSettings == nil {
		return false, false
	}
	for _, jid := range l.both(ctx, cli, chat) {
		settings, err := cli.Store.ChatSettings.GetChatSettings(ctx, jid)
		if err != nil || !settings.Found {
			continue
		}
		muted = muted || settings.MutedUntil.After(time.Now())
		archived = archived || settings.Archived
	}
	return muted, archived
}

// Contact returns the best name for a person and whether the phone's
// address book has them.
func (l *Link) Contact(ctx context.Context, id string) (string, bool) {
	cli := l.client()
	if cli.Store == nil || cli.Store.Contacts == nil {
		return "", false
	}
	var name, fallback string
	for _, jid := range l.both(ctx, cli, id) {
		info, err := cli.Store.Contacts.GetContact(ctx, jid)
		if err != nil || !info.Found {
			continue
		}
		if name == "" {
			name = firstOf(info.FullName, info.FirstName)
		}
		if fallback == "" {
			fallback = firstOf(info.BusinessName, info.PushName)
		}
	}
	if name != "" {
		return name, true
	}
	return fallback, false
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// Group returns what is known about a group, asking WhatsApp at most once
// a minute per group.
func (l *Link) Group(ctx context.Context, chat string) (link.GroupFacts, error) {
	l.mu.Lock()
	entry, ok := l.groups[chat]
	l.mu.Unlock()
	if ok && time.Since(entry.at) < time.Minute {
		return entry.facts, nil
	}
	cli := l.client()
	jid, err := types.ParseJID(chat)
	if err != nil || jid.Server != types.GroupServer {
		return link.GroupFacts{}, &link.Error{Code: link.ErrGroupUnreachable, Detail: "not a group id"}
	}
	info, err := cli.GetGroupInfo(ctx, jid)
	var facts link.GroupFacts
	switch {
	case errors.Is(err, whatsmeow.ErrNotInGroup), errors.Is(err, whatsmeow.ErrGroupNotFound):
		// Not a member: a fact, not a failure.
	case err != nil:
		return link.GroupFacts{}, &link.Error{Code: link.ErrGroupUnreachable, Detail: err.Error()}
	default:
		facts = groupFacts(info, ownUsers(cli))
	}
	l.mu.Lock()
	l.groups[chat] = groupEntry{facts: facts, at: time.Now()}
	l.mu.Unlock()
	return facts, nil
}

func groupFacts(info *types.GroupInfo, own map[string]bool) link.GroupFacts {
	facts := link.GroupFacts{Name: info.Name, Announce: info.IsAnnounce, Community: info.IsParent}
	for _, p := range info.Participants {
		if own[p.JID.User] || own[p.PhoneNumber.User] || own[p.LID.User] {
			facts.Member = true
			facts.IsAdmin = p.IsAdmin || p.IsSuperAdmin
		}
	}
	return facts
}

// ownUsers returns the person's own ids (phone number and opaque id),
// without server and device.
func ownUsers(cli *whatsmeow.Client) map[string]bool {
	own := map[string]bool{}
	if cli.Store == nil {
		return own
	}
	if cli.Store.ID != nil && cli.Store.ID.User != "" {
		own[cli.Store.ID.User] = true
	}
	if lid := cli.Store.GetLID(); lid.User != "" {
		own[lid.User] = true
	}
	delete(own, "")
	return own
}

// ---------------------------------------------------------------- events

func (l *Link) onEvent(cli *whatsmeow.Client, evt any) {
	if l.client() != cli {
		return // an earlier login attempt
	}
	ctx := context.Background()
	switch e := evt.(type) {
	case *events.QR:
		l.mu.Lock()
		select {
		case <-l.ready:
		default:
			close(l.ready)
		}
		l.mu.Unlock()
	case *events.PairSuccess:
		l.watch.on.Store(false)
		l.emit(link.EvPaired{Account: "+" + e.ID.User})
	case *events.PairError:
		l.emit(link.EvPairFailed{Detail: link.Scrub(fmt.Sprint(e.Error))})
	case *events.PairPasskeyRequest:
		l.emit(link.EvPasskeyRequired{})
	case *events.PairPasskeyError:
		l.emit(link.EvPairFailed{Detail: link.Scrub(fmt.Sprint(e.Error)), Passkey: true})
	case *events.PairCodeRefresh:
		l.emit(link.EvPairCodeRefresh{Manual: e.ForceManualRefresh})
	case *events.Connected:
		// Tell WhatsApp this device is not in front of anyone, so the phone
		// keeps getting its notifications.  This is the only presence the
		// skill ever sends.
		if err := cli.SendPresence(ctx, types.PresenceUnavailable); err != nil && !errors.Is(err, whatsmeow.ErrNoPushName) {
			l.log.Warnf("presence: %v", err)
		}
		l.emit(link.EvConnected{})
	case *events.Disconnected:
		if cli.Store == nil || cli.Store.ID == nil {
			l.emit(link.EvPairingClosed{})
		} else {
			l.emit(link.EvDisconnected{})
		}
	case *events.LoggedOut:
		l.stop(cli, link.EvStopped{Reason: logoutReason(e), Detail: e.Reason.String()})
	case *events.TemporaryBan:
		stop := link.EvStopped{Reason: link.TempBanned, Detail: e.Code.String()}
		if e.Expire > 0 {
			stop.Until = time.Now().Add(e.Expire)
		}
		l.stop(cli, stop)
	case *events.StreamReplaced:
		l.stop(cli, link.EvStopped{Reason: link.Replaced})
	case *events.ClientOutdated:
		l.stop(cli, link.EvStopped{Reason: link.Outdated})
	case *events.ConnectFailure:
		l.stop(cli, link.EvStopped{Reason: link.Refused, Detail: e.Reason.String()})
	case *events.Message:
		if m, ok := l.convert(ctx, cli, e); ok {
			l.emit(link.EvMessage{Message: m})
		}
	case *events.Receipt:
		// The person read an incoming message on another device.
		if e.IsFromMe && (e.Type == types.ReceiptTypeRead || e.Type == types.ReceiptTypeReadSelf) {
			ids := make([]string, len(e.MessageIDs))
			for i, id := range e.MessageIDs {
				ids[i] = string(id)
			}
			l.emit(link.EvRead{Chat: l.chatID(ctx, cli, e.Chat, types.EmptyJID), IDs: ids, Time: e.Timestamp})
		}
	case *events.MarkChatAsRead:
		if e.Action.GetRead() {
			l.emit(link.EvChatRead{Chat: l.chatID(ctx, cli, e.JID, types.EmptyJID)})
		}
	case *events.GroupInfo:
		if e.Name != nil && e.Name.Name != "" {
			l.emit(link.EvChatName{Chat: e.JID.ToNonAD().String(), Name: e.Name.Name})
		}
	case *events.JoinedGroup:
		if e.Name != "" {
			l.emit(link.EvChatName{Chat: e.JID.ToNonAD().String(), Name: e.Name})
		}
	case *events.HistorySync:
		l.history(ctx, cli, e)
	}
}

// stop reports that the link stopped and makes sure nothing reconnects.
func (l *Link) stop(cli *whatsmeow.Client, ev link.EvStopped) {
	cli.EnableAutoReconnect = false
	go cli.Disconnect()
	l.emit(ev)
}

// logoutReason tells apart why WhatsApp ended the link.
func logoutReason(e *events.LoggedOut) link.StopReason {
	if !e.OnConnect {
		return link.LoggedOut // removed under Linked devices while connected
	}
	switch e.Reason {
	case events.ConnectFailureMainDeviceGone:
		return link.PhoneGone
	case events.ConnectFailureUnknownLogout:
		// WhatsApp Web's own code calls this one "banned".
		return link.Banned
	}
	return link.LoggedOut
}

func (l *Link) history(ctx context.Context, cli *whatsmeow.Client, e *events.HistorySync) {
	batch := link.EvHistory{Names: map[string]string{}}
	for _, conv := range e.Data.GetConversations() {
		jid, err := types.ParseJID(conv.GetID())
		if err != nil {
			continue
		}
		chat := l.chatID(ctx, cli, jid, types.EmptyJID)
		if k := link.KindOf(chat); k != link.Direct && k != link.Group {
			continue
		}
		if name := firstOf(conv.GetName(), conv.GetDisplayName()); name != "" {
			batch.Names[chat] = name
		}
		for _, hm := range conv.GetMessages() {
			parsed, err := cli.ParseWebMessage(jid, hm.GetMessage())
			if err != nil {
				continue
			}
			if m, ok := l.convert(ctx, cli, parsed); ok {
				batch.Messages = append(batch.Messages, m)
			}
		}
		if len(batch.Messages) >= 500 {
			l.emit(batch)
			batch = link.EvHistory{Names: map[string]string{}}
		}
	}
	if len(batch.Messages) > 0 || len(batch.Names) > 0 {
		l.emit(batch)
	}
}

// chatID returns the canonical id of a chat: the phone number form
// whenever it is known, so one person is one chat however WhatsApp
// addressed the message.
func (l *Link) chatID(ctx context.Context, cli *whatsmeow.Client, chat, alt types.JID) string {
	chat = chat.ToNonAD()
	if chat.Server != types.HiddenUserServer {
		return chat.String()
	}
	if alt.Server == types.DefaultUserServer {
		return alt.ToNonAD().String()
	}
	if cli.Store != nil && cli.Store.LIDs != nil {
		if pn, err := cli.Store.LIDs.GetPNForLID(ctx, chat); err == nil && !pn.IsEmpty() {
			return pn.ToNonAD().String()
		}
	}
	return chat.String()
}

func (l *Link) convert(ctx context.Context, cli *whatsmeow.Client, e *events.Message) (link.Message, bool) {
	info := e.Info
	chat := info.Chat
	alt := info.SenderAlt
	if info.IsFromMe {
		alt = info.RecipientAlt
	}
	// A message sent to a broadcast list shows up in the direct chat with
	// its sender.
	if info.IsIncomingBroadcast() && !info.IsFromMe {
		chat = info.Sender
	}
	m := Convert(e, ownUsers(cli))
	if info.Chat.IsBot() || info.Sender.IsBot() {
		m.Kind = link.Other
		return m, true
	}
	if chat.Server == types.DefaultUserServer || chat.Server == types.HiddenUserServer {
		m.Chat = l.chatID(ctx, cli, chat, alt)
	} else {
		m.Chat = chat.ToNonAD().String()
	}
	m.Kind = link.KindOf(m.Chat)
	switch {
	case info.IsFromMe:
		m.Sender = ""
	case m.Kind == link.Direct:
		m.Sender = m.Chat
	default:
		m.Sender = l.chatID(ctx, cli, info.Sender, info.SenderAlt)
	}
	if m.ID == "" {
		return m, false
	}
	return m, true
}

// Convert reads a library message event into a link.Message, except for
// the chat and sender ids, which need the link's own tables.  own holds the
// person's own ids without server.
func Convert(e *events.Message, own map[string]bool) link.Message {
	msg := e.Message
	m := link.Message{
		ID:         string(e.Info.ID),
		SenderName: e.Info.PushName,
		FromMe:     e.Info.IsFromMe,
		Time:       e.Info.Timestamp,
		ViewOnce:   e.IsViewOnce,
	}
	if pm := msg.GetProtocolMessage(); pm != nil {
		switch pm.GetType() {
		case waE2E.ProtocolMessage_REVOKE:
			m.RevokeOf = pm.GetKey().GetID()
			return m
		case waE2E.ProtocolMessage_MESSAGE_EDIT:
			m.ID = pm.GetKey().GetID()
			m.Edit = true
			msg = pm.GetEditedMessage()
		default:
			return link.Message{} // nothing a person wrote
		}
	}
	if e.IsEdit {
		m.Edit = true
	}
	m.Text, m.Media = content(msg)
	if viewOnce(msg) {
		m.ViewOnce = true
	}
	if ci := contextInfo(msg); ci != nil {
		m.QuotedID = ci.GetStanzaID()
		if quoted := userOf(ci.GetParticipant()); quoted != "" && own[quoted] {
			m.RepliesToMe = true
		}
		for _, mentioned := range ci.GetMentionedJID() {
			if own[userOf(mentioned)] {
				m.MentionsMe = true
			}
		}
	}
	return m
}

// userOf returns the user part of an id: no server, no device.
func userOf(jid string) string {
	user, _, _ := strings.Cut(jid, "@")
	user, _, _ = strings.Cut(user, ":")
	user, _, _ = strings.Cut(user, ".")
	return user
}

// content returns the text of a message and a word for its media.  Media
// itself is never fetched.
func content(msg *waE2E.Message) (text, media string) {
	switch {
	case msg == nil:
		return "", ""
	case msg.GetConversation() != "":
		return msg.GetConversation(), ""
	case msg.ExtendedTextMessage != nil:
		return msg.GetExtendedTextMessage().GetText(), ""
	case msg.ImageMessage != nil:
		return msg.GetImageMessage().GetCaption(), "image"
	case msg.VideoMessage != nil:
		return msg.GetVideoMessage().GetCaption(), "video"
	case msg.PtvMessage != nil:
		return "", "video"
	case msg.AudioMessage != nil:
		return "", "audio"
	case msg.DocumentMessage != nil:
		return firstOf(msg.GetDocumentMessage().GetCaption(), msg.GetDocumentMessage().GetFileName()), "document"
	case msg.StickerMessage != nil:
		return "", "sticker"
	case msg.LocationMessage != nil:
		return msg.GetLocationMessage().GetName(), "location"
	case msg.LiveLocationMessage != nil:
		return "", "location"
	case msg.ContactMessage != nil:
		return msg.GetContactMessage().GetDisplayName(), "contact"
	case msg.ContactsArrayMessage != nil:
		return "", "contact"
	case msg.PollCreationMessage != nil:
		return msg.GetPollCreationMessage().GetName(), "poll"
	case msg.PollCreationMessageV2 != nil:
		return msg.GetPollCreationMessageV2().GetName(), "poll"
	case msg.PollCreationMessageV3 != nil:
		return msg.GetPollCreationMessageV3().GetName(), "poll"
	}
	// Reactions, poll votes, key exchanges and the like are not messages a
	// person reads.
	return "", ""
}

func viewOnce(msg *waE2E.Message) bool {
	return msg.GetImageMessage().GetViewOnce() || msg.GetVideoMessage().GetViewOnce() || msg.GetAudioMessage().GetViewOnce()
}

func contextInfo(msg *waE2E.Message) *waE2E.ContextInfo {
	switch {
	case msg == nil:
		return nil
	case msg.ExtendedTextMessage != nil:
		return msg.GetExtendedTextMessage().GetContextInfo()
	case msg.ImageMessage != nil:
		return msg.GetImageMessage().GetContextInfo()
	case msg.VideoMessage != nil:
		return msg.GetVideoMessage().GetContextInfo()
	case msg.AudioMessage != nil:
		return msg.GetAudioMessage().GetContextInfo()
	case msg.DocumentMessage != nil:
		return msg.GetDocumentMessage().GetContextInfo()
	case msg.StickerMessage != nil:
		return msg.GetStickerMessage().GetContextInfo()
	}
	return nil
}
