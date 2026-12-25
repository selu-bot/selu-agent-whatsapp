package wa

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/build"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	"selu-agent-whatsapp/internal/link"
	"selu-agent-whatsapp/internal/store"
)

var (
	me    = types.NewJID("491700000000", types.DefaultUserServer)
	meLID = types.NewJID("111222333444555", types.HiddenUserServer)
	anna  = types.NewJID("491701111111", types.DefaultUserServer)
	group = types.NewJID("120363000000000001", types.GroupServer)
	own   = map[string]bool{me.User: true, meLID.User: true}
	t0    = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
)

func event(chat, sender types.JID, msg *waE2E.Message) *events.Message {
	e := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsGroup: chat.Server == types.GroupServer},
			ID:            "3EB0AAAA", PushName: "Anna", Timestamp: t0,
		},
		RawMessage: msg,
	}
	return e.UnwrapRaw()
}

func TestConvert(t *testing.T) {
	text := Convert(event(anna, anna, &waE2E.Message{Conversation: proto.String("Kommst du?")}), own)
	if text.Text != "Kommst du?" || text.Media != "" || text.ID != "3EB0AAAA" || text.SenderName != "Anna" || !text.Time.Equal(t0) || text.FromMe {
		t.Errorf("plain text: %+v", text)
	}

	mention := Convert(event(group, anna, &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("@111222333444555 kannst du?"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"111222333444555@lid"}},
	}}), own)
	if !mention.MentionsMe || mention.RepliesToMe || mention.Text == "" {
		t.Errorf("mention by opaque id: %+v", mention)
	}
	other := Convert(event(group, anna, &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("@49170222 kannst du?"),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"491702222222@s.whatsapp.net"}},
	}}), own)
	if other.MentionsMe {
		t.Errorf("a mention of someone else counts as a mention of the person: %+v", other)
	}

	reply := Convert(event(group, anna, &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("Ja genau"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:    proto.String("3EB0MINE"),
			Participant: proto.String("491700000000:12@s.whatsapp.net"),
		},
	}}), own)
	if !reply.RepliesToMe || reply.QuotedID != "3EB0MINE" || reply.MentionsMe {
		t.Errorf("reply to the person's message: %+v", reply)
	}

	image := Convert(event(anna, anna, &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("Schau mal")}}), own)
	if image.Media != "image" || image.Text != "Schau mal" || image.ViewOnce {
		t.Errorf("image with caption: %+v", image)
	}
	voice := Convert(event(anna, anna, &waE2E.Message{AudioMessage: &waE2E.AudioMessage{}}), own)
	if voice.Media != "audio" || voice.Text != "" {
		t.Errorf("voice note: %+v", voice)
	}

	once := Convert(event(anna, anna, &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("nur einmal")}},
	}}), own)
	if !once.ViewOnce {
		t.Errorf("view-once wrapper: %+v", once)
	}
	flagged := Convert(event(anna, anna, &waE2E.Message{ImageMessage: &waE2E.ImageMessage{ViewOnce: proto.Bool(true)}}), own)
	if !flagged.ViewOnce {
		t.Errorf("view-once flag on the image: %+v", flagged)
	}

	revoke := Convert(event(anna, anna, &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_REVOKE.Enum(),
		Key:  &waCommon.MessageKey{ID: proto.String("3EB0GONE")},
	}}), own)
	if revoke.RevokeOf != "3EB0GONE" || revoke.Text != "" {
		t.Errorf("delete for everyone: %+v", revoke)
	}
	edit := Convert(event(anna, anna, &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type:          waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(),
		Key:           &waCommon.MessageKey{ID: proto.String("3EB0ORIG")},
		EditedMessage: &waE2E.Message{Conversation: proto.String("um 6")},
	}}), own)
	if !edit.Edit || edit.ID != "3EB0ORIG" || edit.Text != "um 6" {
		t.Errorf("edit: %+v", edit)
	}

	// Not messages a person reads: nothing to keep.
	for name, msg := range map[string]*waE2E.Message{
		"reaction":     {ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("👍")}},
		"key exchange": {SenderKeyDistributionMessage: &waE2E.SenderKeyDistributionMessage{}},
		"history sync": {ProtocolMessage: &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_HISTORY_SYNC_NOTIFICATION.Enum()}},
	} {
		got := Convert(event(anna, anna, msg), own)
		if got.Text != "" || got.Media != "" || got.RevokeOf != "" || got.Edit {
			t.Errorf("%s was read as a message: %+v", name, got)
		}
	}
}

func TestSendErrors(t *testing.T) {
	cases := map[string]error{
		link.ErrNotWrittenFirst: fmt.Errorf("%w %d", whatsmeow.ErrServerReturnedError, 463),
		link.ErrRateLimited:     fmt.Errorf("%w %d", whatsmeow.ErrServerReturnedError, 429),
		link.ErrRefused:         fmt.Errorf("%w %d", whatsmeow.ErrServerReturnedError, 500),
		link.ErrUnknownDelivery: whatsmeow.ErrMessageTimedOut,
		link.ErrNotConnected:    whatsmeow.ErrNotConnected,
	}
	for want, in := range cases {
		var le *link.Error
		if !errors.As(sendError(in), &le) || le.Code != want {
			t.Errorf("%v became %v, want %s", in, sendError(in), want)
		}
	}
	var le *link.Error
	errors.As(sendError(context.DeadlineExceeded), &le)
	if le.Code != link.ErrUnknownDelivery {
		t.Errorf("a call that ran out of time: %v", le)
	}
	errors.As(sendError(whatsmeow.ErrNotLoggedIn), &le)
	if le.Code != link.ErrNotConnected {
		t.Errorf("not logged in: %v", le)
	}
}

func TestLogoutReasons(t *testing.T) {
	cases := []struct {
		e    events.LoggedOut
		want link.StopReason
	}{
		{events.LoggedOut{OnConnect: false, Reason: events.ConnectFailureLoggedOut}, link.LoggedOut},
		{events.LoggedOut{OnConnect: true, Reason: events.ConnectFailureLoggedOut}, link.LoggedOut},
		{events.LoggedOut{OnConnect: true, Reason: events.ConnectFailureMainDeviceGone}, link.PhoneGone},
		{events.LoggedOut{OnConnect: true, Reason: events.ConnectFailureUnknownLogout}, link.Banned},
	}
	seen := map[link.StopReason]bool{}
	for _, c := range cases {
		got := logoutReason(&c.e)
		if got != c.want {
			t.Errorf("%+v: %s, want %s", c.e, got, c.want)
		}
		seen[got] = true
	}
	if len(seen) != 3 {
		t.Errorf("logged out, phone gone and banned are not told apart: %v", seen)
	}
	// The library itself must still class exactly these as "the link is
	// gone": if that changes, this mapping has to be looked at again.
	for _, r := range []events.ConnectFailureReason{events.ConnectFailureLoggedOut, events.ConnectFailureMainDeviceGone, events.ConnectFailureUnknownLogout} {
		if !r.IsLoggedOut() {
			t.Errorf("the library no longer treats %d as logged out", r)
		}
	}
	if events.ConnectFailureTempBanned.IsLoggedOut() {
		t.Error("the library now deletes the session on a temporary ban")
	}
}

func TestPairErrors(t *testing.T) {
	const number = "491712345678"
	request := &waBinary.Node{Tag: "iq", Attrs: waBinary.Attrs{"type": "error"}, Content: []waBinary.Node{{
		Tag: "link_code_companion_reg", Attrs: waBinary.Attrs{"jid": types.NewJID(number, types.DefaultUserServer)},
	}}}
	cases := []struct {
		in     error
		code   string
		status int
		detail string
	}{
		{whatsmeow.ErrPhoneNumberIsNotInternational, link.ErrPhoneInvalid, 0, ""},
		{whatsmeow.ErrPhoneNumberTooShort, link.ErrPhoneInvalid, 0, ""},
		// A refusal is passed on with WhatsApp's status and word, and as
		// nothing more specific: a 400 does not say what was refused.
		{whatsmeow.ErrIQBadRequest, link.ErrRefused, 400, "bad-request"},
		{whatsmeow.ErrIQForbidden, link.ErrRefused, 403, "forbidden"},
		{whatsmeow.ErrIQNotAcceptable, link.ErrRefused, 406, "not-acceptable"},
		{whatsmeow.ErrIQServiceUnavailable, link.ErrRefused, 503, "service-unavailable"},
		{fmt.Errorf("wrapped: %w", whatsmeow.ErrIQBadRequest), link.ErrRefused, 400, "bad-request"},
		{&whatsmeow.IQError{RawNode: request}, link.ErrRefused, 0, ""},
		{whatsmeow.ErrIQRateOverLimit, link.ErrRateLimited, 429, "rate-overlimit"},
		{whatsmeow.ErrIQTimedOut, link.ErrNoAnswer, 0, ""},
		{context.DeadlineExceeded, link.ErrNoAnswer, 0, ""},
		{whatsmeow.ErrIQDisconnected, link.ErrConnectionLost, 0, ""},
		{&whatsmeow.DisconnectedError{Action: "info query", Node: request}, link.ErrConnectionLost, 0, ""},
		{whatsmeow.ErrNotConnected, link.ErrConnectionLost, 0, ""},
		{&whatsmeow.ElementMissingError{Tag: "link_code_pairing_ref", In: "code link registration response"}, link.ErrUnexpectedAnswer, 0, "missing link_code_pairing_ref"},
		{fmt.Errorf("unexpected type in answer for %s", number), link.ErrUnexpectedAnswer, 0, "unexpected type in answer for #"},
	}
	for _, c := range cases {
		var le *link.Error
		if !errors.As(pairError(c.in), &le) || le.Code != c.code || le.Status != c.status {
			t.Errorf("%v became %v, want %s with status %d", c.in, pairError(c.in), c.code, c.status)
			continue
		}
		if c.detail != "" && le.Detail != c.detail {
			t.Errorf("%v: detail %q, want %q", c.in, le.Detail, c.detail)
		}
		// The library's text of an error can quote the request, which
		// holds the number.  None of it is kept.
		if strings.Contains(le.Detail, number) || strings.Contains(le.Error(), number) {
			t.Errorf("%v: the number is in what is kept: %v", c.in, le)
		}
	}
	if pairError(nil) != nil {
		t.Error("no error became an error")
	}
}

// lines collects what the filtered log lets through.
type lines struct{ got []string }

func (l *lines) add(level, msg string, args ...any) {
	l.got = append(l.got, level+" "+fmt.Sprintf(msg, args...))
}
func (l *lines) Warnf(msg string, args ...any)  { l.add("WARN", msg, args...) }
func (l *lines) Errorf(msg string, args ...any) { l.add("ERROR", msg, args...) }
func (l *lines) Infof(msg string, args ...any)  { l.add("INFO", msg, args...) }
func (l *lines) Debugf(msg string, args ...any) { l.add("DEBUG", msg, args...) }
func (l *lines) Sub(string) waLog.Logger        { return l }

func TestLibraryLogIsFiltered(t *testing.T) {
	out := &lines{}
	log := &filteredLog{out: out, watch: &loginWatch{}}
	// What tells about the connection is written.
	log.Infof("Got 515 code, reconnecting...")
	log.Infof("Got %s connect failure, sending LoggedOut event and deleting session", "401: logged out from another device")
	log.Infof("Successfully authenticated")
	log.Warnf("Received stream end frame")
	log.Errorf("Failed to handle code pair notification: %s", "pairing ref mismatch in code pair notification")
	// What names the account is not, or is written without it.
	log.Infof("Successfully paired %s", me)
	log.Infof("Updated LID to %s", meLID)
	log.Infof("Got prekey count from server: %s", "<notification from='"+me.String()+"'/>")
	log.Infof("A line a later version of the library adds about %s", me)
	log.Debugf("%s", "<message from='"+anna.String()+"'>hello</message>")
	log.Sub("Recv").Debugf("%s", &waBinary.Node{Tag: "message", Attrs: waBinary.Attrs{"from": anna}})
	want := []string{
		"INFO Got 515 code, reconnecting...",
		"INFO Got 401: logged out from another device connect failure, sending LoggedOut event and deleting session",
		"INFO Successfully authenticated",
		"WARN Received stream end frame",
		"ERROR Failed to handle code pair notification: pairing ref mismatch in code pair notification",
		"INFO Successfully paired",
	}
	if strings.Join(out.got, "\n") != strings.Join(want, "\n") {
		t.Errorf("written:\n%s\nwant:\n%s", strings.Join(out.got, "\n"), strings.Join(want, "\n"))
	}
	for _, line := range out.got {
		if strings.Contains(line, me.User) || strings.Contains(line, meLID.User) || strings.Contains(line, anna.User) {
			t.Errorf("an account is named: %s", line)
		}
	}
}

// The library handles the code the person typed on the phone without
// telling anyone.  What it hands to its debug log of received nodes is the
// only place to see it arrive; the skill reads the kind of node there and
// writes none of it.
func TestLoginWatchSeesTheCodeEntryArrive(t *testing.T) {
	var seen []any
	watch := &loginWatch{seen: func(ev any) { seen = append(seen, ev) }}
	out := &lines{}
	recv := (&filteredLog{out: out, watch: watch}).Sub("Recv")
	entry := &waBinary.Node{Tag: "notification", Attrs: waBinary.Attrs{"from": types.ServerJID, "type": "link_code_companion_reg"}, Content: []waBinary.Node{{
		Tag: "link_code_companion_reg", Attrs: waBinary.Attrs{"stage": "primary_hello"}, Content: []waBinary.Node{
			{Tag: "link_code_pairing_ref", Content: []byte("ref")},
			{Tag: "primary_identity_pub", Content: []byte("key")},
		},
	}}}
	// A linked connection is never listened in on.
	recv.Debugf("%s", entry)
	if len(seen) != 0 {
		t.Fatalf("a linked connection was listened in on: %v", seen)
	}
	watch.on.Store(true)
	recv.Debugf("%s", entry)
	recv.Debugf("%s", &waBinary.Node{Tag: "notification", Content: []waBinary.Node{{Tag: "link_code_companion_reg", Attrs: waBinary.Attrs{"stage": "refresh_code"}}}})
	recv.Debugf("%s", &waBinary.Node{Tag: "stream:error", Attrs: waBinary.Attrs{"code": "515"}})
	recv.Debugf("%s", &waBinary.Node{Tag: "stream:error", Content: []waBinary.Node{{Tag: "conflict", Attrs: waBinary.Attrs{"type": "replaced"}}}})
	recv.Debugf("%s", &waBinary.Node{Tag: "failure", Attrs: waBinary.Attrs{"reason": "405"}})
	recv.Debugf("%s", &waBinary.Node{Tag: "iq", Attrs: waBinary.Attrs{"from": types.ServerJID}, Content: []waBinary.Node{{Tag: "pair-device"}}})
	recv.Debugf("%s", &waBinary.Node{Tag: "notification", Attrs: waBinary.Attrs{"type": "encrypt"}})
	want := []any{
		link.EvPairCodeEntered{Stage: "primary_hello"},
		link.EvLoginSignal{Kind: "stream_error", Code: "515"},
		link.EvLoginSignal{Kind: "stream_error", Code: "conflict"},
		link.EvLoginSignal{Kind: "failure", Code: "405"},
	}
	if fmt.Sprint(seen) != fmt.Sprint(want) {
		t.Errorf("seen %v, want %v", seen, want)
	}
	if len(out.got) != 0 {
		t.Errorf("a received node was written: %v", out.got)
	}
}

// The filter and the watch lean on how this version of the library logs.
// When the pin moves, this says what changed: an info line the filter
// does not know (decide whether it may be written), or the hand-over of
// received nodes to the debug log gone (the code entry would no longer be
// seen).
func TestLibraryLogsAsTheFilterExpects(t *testing.T) {
	pkg, err := build.Import("go.mau.fi/whatsmeow", ".", build.FindOnly)
	if err != nil || pkg.Dir == "" {
		t.Fatalf("the library's source was not found: %v", err)
	}
	info := regexp.MustCompile(`\.Infof\("((?:[^"\\]|\\.)*)"`)
	read, formats := 0, 0
	var client, pairCode string
	err = filepath.WalkDir(pkg.Dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "util/log") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		read++
		switch filepath.Base(path) {
		case "client.go":
			client = string(raw)
		case "pair-code.go":
			pairCode = string(raw)
		}
		for _, m := range info.FindAllStringSubmatch(string(raw), -1) {
			formats++
			if _, known := infoLines[m[1]]; !known && m[1] != pairedLine {
				t.Errorf("%s: an info line the filter does not know: %q", filepath.Base(path), m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if read < 30 || formats < 10 {
		t.Fatalf("read %d files and %d info lines of the library", read, formats)
	}
	for format := range infoLines {
		if strings.Contains(format, "paired") || strings.Contains(format, "LID") {
			if infoLines[format] {
				t.Errorf("an info line that names the account is written: %q", format)
			}
		}
	}
	if !strings.Contains(client, `cli.recvLog.Debugf("%s", node)`) || !strings.Contains(client, `log.Sub("Recv")`) {
		t.Error("the library no longer hands received nodes to its Recv debug log: the code entry is not seen any more")
	}
	if !strings.Contains(pairCode, `"link_code_companion_reg"`) || !strings.Contains(pairCode, `"refresh_code"`) {
		t.Error("the library reads the code entry from another node than the watch looks for")
	}
}

func TestDeviceName(t *testing.T) {
	browser, system := splitDeviceName("Chrome (Linux)")
	if browser != "Chrome" || system != "Linux" {
		t.Errorf("%q %q", browser, system)
	}
	if pairClientType("Chrome") != whatsmeow.PairClientChrome || pairClientType("Firefox") != whatsmeow.PairClientFirefox ||
		pairClientType("Selu WhatsApp Bridge") != whatsmeow.PairClientChrome {
		t.Error("client type")
	}
}

func TestGroupFacts(t *testing.T) {
	info := &types.GroupInfo{
		GroupName:     types.GroupName{Name: "Family"},
		GroupAnnounce: types.GroupAnnounce{IsAnnounce: true},
		Participants: []types.GroupParticipant{
			{JID: types.NewJID("999", types.HiddenUserServer), LID: types.NewJID("999", types.HiddenUserServer)},
			{JID: meLID, LID: meLID, IsAdmin: true},
		},
	}
	f := groupFacts(info, own)
	if !f.Member || !f.IsAdmin || !f.Announce || f.Name != "Family" || f.Community {
		t.Errorf("member by opaque id: %+v", f)
	}
	info.Participants = info.Participants[:1]
	if f := groupFacts(info, own); f.Member {
		t.Errorf("not a member: %+v", f)
	}
}

// The link opens the library's session tables inside the encrypted store,
// and what the library writes there is not readable on disk either.
func TestLibraryTablesLiveInTheEncryptedStore(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir, [32]byte{9})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	l, err := New(ctx, st.DB(), store.Driver, "Chrome (Linux)")
	if err != nil {
		t.Fatal(err)
	}
	if l.Linked() || l.Connected() || l.Account() != "" {
		t.Fatal("a new store is linked")
	}
	if muted, archived := l.ChatState(ctx, anna.String()); muted || archived {
		t.Error("an unknown chat is muted or archived")
	}

	// A device as it is after pairing, made locally: keys the library
	// generated, an id, and what the phone would sync.
	cli := l.client()
	device := cli.Store
	id := types.NewADJID(me.User, 0, 7)
	device.ID = &id
	device.LID = meLID
	device.PushName = "Jan Geheimname"
	device.Account = &waAdv.ADVSignedDeviceIdentity{
		Details:             []byte("details"),
		AccountSignature:    make([]byte, 64),
		AccountSignatureKey: make([]byte, 32),
		DeviceSignature:     make([]byte, 64),
	}
	if err := device.Save(ctx); err != nil {
		t.Fatalf("saving the device: %v", err)
	}
	if !l.Linked() || l.Account() != "+491700000000" {
		t.Errorf("linked: %v, account %q", l.Linked(), l.Account())
	}
	if err := device.Contacts.PutContactName(ctx, anna, "Anna", "Anna Adressbuch"); err != nil {
		t.Fatal(err)
	}
	bert := types.NewJID("491702222222", types.DefaultUserServer)
	if _, _, err := device.Contacts.PutPushName(ctx, bert, "Bert Pushname"); err != nil {
		t.Fatal(err)
	}
	if name, known := l.Contact(ctx, anna.String()); name != "Anna Adressbuch" || !known {
		t.Errorf("contact from the address book: %q %v", name, known)
	}
	if name, known := l.Contact(ctx, bert.String()); name != "Bert Pushname" || known {
		t.Errorf("someone who is not in the address book: %q %v", name, known)
	}
	if name, known := l.Contact(ctx, "491703333333@s.whatsapp.net"); name != "" || known {
		t.Errorf("a stranger: %q %v", name, known)
	}

	// Muted and archived, as the phone syncs them; also when the phone
	// names the chat by its opaque id.
	if err := device.ChatSettings.PutMutedUntil(ctx, anna, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if muted, archived := l.ChatState(ctx, anna.String()); !muted || archived {
		t.Errorf("muted chat: %v %v", muted, archived)
	}
	if err := device.ChatSettings.PutMutedUntil(ctx, anna, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if muted, _ := l.ChatState(ctx, anna.String()); muted {
		t.Error("a mute that ran out still counts")
	}
	bertLID := types.NewJID("555666777888999", types.HiddenUserServer)
	if err := device.LIDs.PutLIDMapping(ctx, bertLID, bert); err != nil {
		t.Fatal(err)
	}
	if err := device.ChatSettings.PutArchived(ctx, bertLID, true); err != nil {
		t.Fatal(err)
	}
	if _, archived := l.ChatState(ctx, bert.String()); !archived {
		t.Error("a chat archived under its opaque id is not seen as archived")
	}
	if got := l.chatID(ctx, cli, bertLID, types.EmptyJID); got != bert.String() {
		t.Errorf("canonical id of an opaque chat: %s", got)
	}
	if got := l.chatID(ctx, cli, types.NewJID("123123123", types.HiddenUserServer), types.EmptyJID); got != "123123123@lid" {
		t.Errorf("an opaque chat without a known number: %s", got)
	}

	// Nothing of it is readable in the files.
	st.Close()
	entries, _ := os.ReadDir(dir)
	total := 0
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		total += len(raw)
		for _, plain := range []string{"Anna Adressbuch", "Jan Geheimname", "Bert Pushname", "491700000000", "whatsmeow_device", "whatsmeow_contacts"} {
			if bytes.Contains(raw, []byte(plain)) {
				t.Errorf("%s holds %q in the clear", e.Name(), plain)
			}
		}
	}
	if total < 16384 {
		t.Fatalf("only %d bytes on disk", total)
	}

	// And after a restart the link is still there.
	st, err = store.Open(dir, [32]byte{9})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	l, err = New(ctx, st.DB(), store.Driver, "Chrome (Linux)")
	if err != nil {
		t.Fatal(err)
	}
	if !l.Linked() || l.Account() != "+491700000000" {
		t.Errorf("after a restart: linked %v, account %q", l.Linked(), l.Account())
	}
}

// What the skill must never do, it has no code for.  This reads the
// skill's own source and fails if a library call for one of those things
// appears anywhere outside the tests.
// The message that points to an uploaded file carries what the other side
// needs to fetch and open it, and nothing that marks it as forwarded.
func TestFileMessage(t *testing.T) {
	up := whatsmeow.UploadResponse{URL: "https://mmg.whatsapp.net/x", DirectPath: "/v/x", MediaKey: []byte{1}, FileEncSHA256: []byte{2}, FileSHA256: []byte{3}, FileLength: 1234}
	pic := fileMessage(link.File{Kind: link.FilePicture, MimeType: "image/jpeg", Name: "a.jpg", Caption: "Schau mal", Width: 640, Height: 480, Thumbnail: []byte{9}}, up, nil)
	im := pic.GetImageMessage()
	if im == nil || pic.GetDocumentMessage() != nil || pic.GetConversation() != "" {
		t.Fatalf("a picture: %v", pic)
	}
	if im.GetCaption() != "Schau mal" || im.GetMimetype() != "image/jpeg" || im.GetURL() != up.URL || im.GetDirectPath() != up.DirectPath ||
		!bytes.Equal(im.GetMediaKey(), up.MediaKey) || !bytes.Equal(im.GetFileEncSHA256(), up.FileEncSHA256) || !bytes.Equal(im.GetFileSHA256(), up.FileSHA256) ||
		im.GetFileLength() != 1234 || im.GetWidth() != 640 || im.GetHeight() != 480 || !bytes.Equal(im.GetJPEGThumbnail(), []byte{9}) {
		t.Errorf("picture message: %v", im)
	}
	if im.GetViewOnce() || im.GetContextInfo() != nil {
		t.Errorf("picture message: view once %v, context %v", im.GetViewOnce(), im.GetContextInfo())
	}
	bare := fileMessage(link.File{Kind: link.FilePicture, MimeType: "image/jpeg"}, up, nil).GetImageMessage()
	if bare.Caption != nil || bare.Width != nil {
		t.Errorf("a picture alone: caption %v, width %v", bare.Caption, bare.Width)
	}

	doc := fileMessage(link.File{Kind: link.FileDocument, MimeType: "application/pdf", Name: "Rechnung.pdf"}, up,
		&link.Quote{ID: "3EB0AAAA", Sender: anna.String(), Text: "Schickst du sie?"})
	dm := doc.GetDocumentMessage()
	if dm == nil || doc.GetImageMessage() != nil {
		t.Fatalf("a file: %v", doc)
	}
	if dm.GetFileName() != "Rechnung.pdf" || dm.GetMimetype() != "application/pdf" || dm.GetFileLength() != 1234 || dm.GetURL() != up.URL || dm.Caption != nil {
		t.Errorf("file message: %v", dm)
	}
	ci := dm.GetContextInfo()
	if ci.GetStanzaID() != "3EB0AAAA" || ci.GetParticipant() != anna.String() || ci.GetQuotedMessage().GetConversation() != "Schickst du sie?" {
		t.Errorf("reply: %v", ci)
	}
}

func TestNeverList(t *testing.T) {
	forbidden := map[string]string{
		`\.MarkRead\(`:                "marks messages as read",
		`\.SendChatPresence\(`:        "shows typing",
		`PresenceAvailable`:           "marks the account as online",
		`\.SubscribePresence\(`:       "needs the account to be online",
		`StatusBroadcastJID`:          "posts a status",
		`\.JoinGroup`:                 "joins a group",
		`\.CreateGroup\(`:             "creates a group",
		`\.LeaveGroup\(`:              "leaves a group",
		`\.UpdateGroupParticipants\(`: "changes a group",
		`IsForwarded|ForwardingScore`: "forwards a message",
		`\.Download\w*\(`:             "fetches media",
		`\.UploadNewsletter`:          "uploads into a channel",
		`\.BuildReaction\(`:           "reacts to a message",
		`\.BuildEdit\(`:               "edits a message",
		`\.BuildPollVote\(`:           "votes in a poll",
		`\.SendAppState\(`:            "changes mute, archive or read state on the phone",
		`\.SetStatusMessage\(`:        "changes the profile",
		`\.SetDisappearingTimer\(`:    "changes a chat's settings",
		`Newsletter[A-Z]\w*\(`:        "acts in a channel",
		`\.SendPasskeyResponse\(`:     "answers the passkey step",
		`\.IsOnWhatsApp\(`:            "looks up numbers that never wrote",
	}
	root := filepath.Join("..", "..")
	files := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, string(filepath.Separator)+"pb"+string(filepath.Separator)) {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		code := stripComments(string(raw))
		for pattern, what := range forbidden {
			if regexp.MustCompile(pattern).MatchString(code) {
				t.Errorf("%s: code that %s (%s)", path, what, pattern)
			}
		}
		// Deleting for everyone is only ever built for the person's own
		// message.
		for _, call := range regexp.MustCompile(`BuildRevoke\([^)]*\)`).FindAllString(code, -1) {
			if !strings.Contains(call, "types.EmptyJID") {
				t.Errorf("%s: %s can name someone else's message", path, call)
			}
		}
		// The only presence ever sent is "unavailable".
		for _, call := range regexp.MustCompile(`SendPresence\([^)]*\)`).FindAllString(code, -1) {
			if !strings.Contains(call, "types.PresenceUnavailable") {
				t.Errorf("%s: %s", path, call)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 8 {
		t.Fatalf("only %d source files were read", files)
	}
}

func stripComments(code string) string {
	var out []string
	for _, line := range strings.Split(code, "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
