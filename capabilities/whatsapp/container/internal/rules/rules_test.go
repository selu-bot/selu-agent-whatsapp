package rules

import (
	"strings"
	"testing"
	"time"

	"selu-agent-whatsapp/internal/config"
	"selu-agent-whatsapp/internal/contract"
	"selu-agent-whatsapp/internal/link"
)

var t0 = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

const (
	anna   = "491701111111@s.whatsapp.net"
	bert   = "491702222222@s.whatsapp.net"
	family = "120363000000000001@g.us"
)

func msg(chat string, mod func(*link.Message)) link.Message {
	m := link.Message{ID: "M1", Chat: chat, Kind: link.KindOf(chat), Sender: anna, Time: t0, Text: "hello"}
	if mod != nil {
		mod(&m)
	}
	return m
}

func TestKindOf(t *testing.T) {
	for id, want := range map[string]link.ChatKind{
		anna:                            link.Direct,
		"123456789012345@lid":           link.Direct,
		family:                          link.Group,
		"status@broadcast":              link.Status,
		"1234567890@broadcast":          link.Broadcast,
		"120363111111111111@newsletter": link.Channel,
		"13135550002@bot":               link.Other,
		"491701111111:3@s.whatsapp.net": link.Other,
		"":                              link.Other,
		"nonsense":                      link.Other,
		"@g.us":                         link.Other,
	} {
		if got := link.KindOf(id); got != want {
			t.Errorf("KindOf(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestClassify(t *testing.T) {
	cfg := config.Default()
	known := Facts{Now: t0, InAddressBook: true}
	cases := []struct {
		name   string
		m      link.Message
		f      Facts
		keep   bool
		signal string
		why    string
	}{
		{"direct chat from a contact is reported", msg(anna, nil), known, true, SignalMessage, "direct"},
		{"direct chat the person wrote in before is reported", msg(anna, nil), Facts{Now: t0, PersonWroteBefore: true}, true, SignalMessage, "direct"},
		{"muted direct chat is kept, not reported", msg(anna, nil), Facts{Now: t0, InAddressBook: true, Muted: true}, true, "", "muted"},
		{"archived direct chat is kept, not reported", msg(anna, nil), Facts{Now: t0, InAddressBook: true, Archived: true}, true, "", "archived"},
		{"unknown number is only 'someone new wrote'", msg(anna, nil), Facts{Now: t0}, true, SignalNewContact, "unknown_sender"},
		{"unknown number in a muted chat is not reported", msg(anna, nil), Facts{Now: t0, Muted: true}, true, "", "muted"},
		{"own message is kept, never reported", msg(anna, func(m *link.Message) { m.FromMe = true }), known, true, "", "own"},
		{"history is kept, never reported", msg(anna, func(m *link.Message) { m.History = true }), known, true, "", "history"},
		{"message replayed after a long time is not news", msg(anna, func(m *link.Message) { m.Time = t0.Add(-25 * time.Hour) }), known, true, "", "old"},
		{"media without text is reported", msg(anna, func(m *link.Message) { m.Text = ""; m.Media = "image" }), known, true, SignalMessage, "direct"},
		{"nothing readable is dropped", msg(anna, func(m *link.Message) { m.Text = "" }), known, false, "", "empty"},
		{"undecryptable is dropped", msg(anna, func(m *link.Message) { m.Unreadable = true }), known, false, "", "unreadable"},

		{"group message is kept, not reported", msg(family, nil), known, true, "", "group_not_addressed"},
		{"group mention is reported", msg(family, func(m *link.Message) { m.MentionsMe = true }), known, true, SignalGroupMention, "group_addressed"},
		{"group reply to the person is reported", msg(family, func(m *link.Message) { m.RepliesToMe = true }), known, true, SignalGroupMention, "group_addressed"},
		{"mention in a muted group is not reported", msg(family, func(m *link.Message) { m.MentionsMe = true }), Facts{Now: t0, Muted: true}, true, "", "muted"},
		{"mention in an archived group is not reported", msg(family, func(m *link.Message) { m.MentionsMe = true }), Facts{Now: t0, Archived: true}, true, "", "archived"},

		{"status is never kept", msg("status@broadcast", nil), known, false, "", "not_a_chat"},
		{"status that mentions the person is never kept", msg("status@broadcast", func(m *link.Message) { m.MentionsMe = true }), known, false, "", "not_a_chat"},
		{"channel is never kept", msg("120363111111111111@newsletter", nil), known, false, "", "not_a_chat"},
		{"broadcast list is never kept", msg("1234567890@broadcast", nil), known, false, "", "not_a_chat"},
		{"bot is never kept", msg("13135550002@bot", nil), known, false, "", "not_a_chat"},
		{"view-once is never kept", msg(anna, func(m *link.Message) { m.ViewOnce = true; m.Media = "image" }), known, false, "", "view_once"},
		{"view-once in a group that mentions the person is never kept", msg(family, func(m *link.Message) { m.ViewOnce = true; m.MentionsMe = true }), known, false, "", "view_once"},
	}
	for _, c := range cases {
		v := Classify(c.m, c.f, cfg)
		if v.Keep != c.keep || v.Signal != c.signal || v.Why != c.why {
			t.Errorf("%s: got %+v, want keep=%v signal=%q why=%q", c.name, v, c.keep, c.signal, c.why)
		}
	}
}

func TestClassifyGroupMessagesCanBeLeftOut(t *testing.T) {
	cfg := config.Default()
	cfg.StoreGroupMessages = false
	if v := Classify(msg(family, nil), Facts{Now: t0}, cfg); v.Keep {
		t.Errorf("group message kept although the store leaves groups out: %+v", v)
	}
	if v := Classify(msg(family, func(m *link.Message) { m.MentionsMe = true }), Facts{Now: t0}, cfg); !v.Keep || v.Signal != SignalGroupMention {
		t.Errorf("a mention is still kept and reported: %+v", v)
	}
}

func TestExcerpt(t *testing.T) {
	if got := Excerpt("  a\n\nb\tc  ", 20); got != "a b c" {
		t.Errorf("whitespace: %q", got)
	}
	long := strings.Repeat("ä", 200)
	got := Excerpt(long, 160)
	if n := len([]rune(got)); n != 160 || !strings.HasSuffix(got, "…") {
		t.Errorf("cut to %d runes, ends %q", n, got[len(got)-3:])
	}
	if got := Shown("", "image"); got != "[image]" {
		t.Errorf("Shown: %q", got)
	}
}

func TestCoalescer(t *testing.T) {
	c := NewCoalescer(30*time.Second, 120*time.Second)
	c.Add(anna, t0)
	c.Add(anna, t0.Add(10*time.Second))
	c.Add(bert, t0.Add(10*time.Second))
	if due := c.Due(t0.Add(35 * time.Second)); len(due) != 0 {
		t.Fatalf("due while the chats are not quiet yet: %v", due)
	}
	due := c.Due(t0.Add(40 * time.Second))
	if len(due) != 2 {
		t.Fatalf("after 30 quiet seconds both chats are due, got %v", due)
	}
	if c.Waiting(anna) || len(c.Due(t0.Add(41*time.Second))) != 0 {
		t.Fatal("a due chat is reported once")
	}

	// A chat that never goes quiet is due after the maximum.
	for i := 0; i <= 12; i++ {
		c.Add(anna, t0.Add(time.Duration(i)*10*time.Second))
	}
	if due := c.Due(t0.Add(119 * time.Second)); len(due) != 0 {
		t.Fatalf("due before the maximum: %v", due)
	}
	if due := c.Due(t0.Add(120 * time.Second)); len(due) != 1 {
		t.Fatalf("not due at the maximum: %v", due)
	}

	c.Add(anna, t0)
	c.Drop(anna)
	if due := c.Due(t0.Add(time.Hour)); len(due) != 0 {
		t.Fatalf("a dropped chat came due: %v", due)
	}
}

func TestRef(t *testing.T) {
	chat, id, ok := ParseRef(Ref(anna, "3EB0ABC"))
	if !ok || chat != anna || id != "3EB0ABC" {
		t.Fatalf("round trip: %q %q %v", chat, id, ok)
	}
	for _, bad := range []string{"", "3EB0ABC", "/3EB0", anna + "/"} {
		if _, _, ok := ParseRef(bad); ok {
			t.Errorf("ParseRef(%q) accepted", bad)
		}
	}
}

func code(f *contract.Failure) string {
	if f == nil {
		return ""
	}
	return f.Code
}

func TestCheckSend(t *testing.T) {
	cfg := config.Default()
	direct := SendFacts{OtherHasWritten: true}
	member := SendFacts{GroupKnown: true, Group: link.GroupFacts{Member: true}}
	reply := func(f SendFacts) SendFacts { f.ReplyFound = true; return f }
	cases := []struct {
		name string
		req  SendRequest
		f    SendFacts
		want string
	}{
		{"reply into a direct chat where the other wrote", SendRequest{ToolSendDirect, anna, "", "ok"}, direct, ""},
		{"reply to a message of the same chat", SendRequest{ToolSendDirect, anna, Ref(anna, "M1"), "ok"}, reply(direct), ""},
		{"reply to a message of another chat", SendRequest{ToolSendDirect, bert, Ref(anna, "M1"), "ok"}, reply(direct), "other_chat"},
		{"reply to a group message sent to a person", SendRequest{ToolSendDirect, anna, Ref(family, "M1"), "ok"}, reply(direct), "other_chat"},
		{"reply to a direct message sent to a group", SendRequest{ToolSendGroup, family, Ref(anna, "M1"), "ok"}, reply(member), "other_chat"},
		{"reply to a group message goes to that group", SendRequest{ToolSendGroup, family, Ref(family, "M1"), "ok"}, reply(member), ""},
		{"reply to a message of another group", SendRequest{ToolSendGroup, "120363000000000002@g.us", Ref(family, "M1"), "ok"}, reply(member), "other_chat"},
		{"reply to a message that is not there", SendRequest{ToolSendDirect, anna, Ref(anna, "GONE"), "ok"}, direct, "unknown_message"},
		{"reply_to that is no reference", SendRequest{ToolSendDirect, anna, "M1", "ok"}, direct, "invalid_reply_to"},

		{"never starts a chat", SendRequest{ToolSendDirect, bert, "", "ok"}, SendFacts{}, "never_first"},
		{"never a status", SendRequest{ToolSendDirect, "status@broadcast", "", "ok"}, direct, "never_status"},
		{"never a status through the group tool", SendRequest{ToolSendGroup, "status@broadcast", "", "ok"}, member, "never_status"},
		{"never a channel", SendRequest{ToolSendDirect, "120363111111111111@newsletter", "", "ok"}, direct, "never_channel"},
		{"never a broadcast list", SendRequest{ToolSendDirect, "1234567890@broadcast", "", "ok"}, direct, "never_broadcast"},
		{"not a chat id", SendRequest{ToolSendDirect, "Anna", "", "ok"}, direct, "unknown_chat"},
		{"a device is not a chat", SendRequest{ToolSendDirect, "491701111111:2@s.whatsapp.net", "", "ok"}, direct, "unknown_chat"},
		{"no chat", SendRequest{ToolSendDirect, "", "", "ok"}, direct, "chat_required"},

		{"the direct tool never writes into a group", SendRequest{ToolSendDirect, family, "", "ok"}, SendFacts{OtherHasWritten: true, GroupKnown: true, Group: link.GroupFacts{Member: true}}, "not_a_direct_chat"},
		{"the group tool never writes into a direct chat", SendRequest{ToolSendGroup, anna, "", "ok"}, direct, "not_a_group"},
		{"group the person is a member of", SendRequest{ToolSendGroup, family, "", "ok"}, member, ""},
		{"group the person is not in", SendRequest{ToolSendGroup, family, "", "ok"}, SendFacts{GroupKnown: true}, "not_a_member"},
		{"group that could not be asked about", SendRequest{ToolSendGroup, family, "", "ok"}, SendFacts{}, "group_unknown"},
		{"group where only admins write", SendRequest{ToolSendGroup, family, "", "ok"}, SendFacts{GroupKnown: true, Group: link.GroupFacts{Member: true, Announce: true}}, "group_read_only"},
		{"admin in such a group", SendRequest{ToolSendGroup, family, "", "ok"}, SendFacts{GroupKnown: true, Group: link.GroupFacts{Member: true, Announce: true, IsAdmin: true}}, ""},
		{"community is not a chat", SendRequest{ToolSendGroup, family, "", "ok"}, SendFacts{GroupKnown: true, Group: link.GroupFacts{Member: true, Community: true}}, "not_a_group"},
		{"a tool that does not send", SendRequest{"forward_message", anna, "", "ok"}, direct, "unknown_tool"},

		{"empty text", SendRequest{ToolSendDirect, anna, "", "  \n "}, direct, "empty_text"},
		{"text too long", SendRequest{ToolSendDirect, anna, "", strings.Repeat("x", 4097)}, direct, "text_too_long"},

		{"a picture alone into a direct chat", SendRequest{ToolSendFileDirect, anna, "", ""}, direct, ""},
		{"a picture with a text", SendRequest{ToolSendFileDirect, anna, "", "Schau mal"}, direct, ""},
		{"a picture as a reply", SendRequest{ToolSendFileDirect, anna, Ref(anna, "M1"), ""}, reply(direct), ""},
		{"a picture as a reply to another chat's message", SendRequest{ToolSendFileDirect, bert, Ref(anna, "M1"), ""}, reply(direct), "other_chat"},
		{"a picture never starts a chat", SendRequest{ToolSendFileDirect, bert, "", ""}, SendFacts{}, "never_first"},
		{"a picture never as a status", SendRequest{ToolSendFileDirect, "status@broadcast", "", ""}, direct, "never_status"},
		{"a picture never into a channel", SendRequest{ToolSendFileGroup, "120363111111111111@newsletter", "", ""}, member, "never_channel"},
		{"the direct file tool never writes into a group", SendRequest{ToolSendFileDirect, family, "", ""}, SendFacts{OtherHasWritten: true, GroupKnown: true, Group: link.GroupFacts{Member: true}}, "not_a_direct_chat"},
		{"the group file tool never writes into a direct chat", SendRequest{ToolSendFileGroup, anna, "", ""}, direct, "not_a_group"},
		{"a picture into a group the person is in", SendRequest{ToolSendFileGroup, family, "", ""}, member, ""},
		{"a picture into a group the person is not in", SendRequest{ToolSendFileGroup, family, "", ""}, SendFacts{GroupKnown: true}, "not_a_member"},
		{"a picture into a group that could not be asked about", SendRequest{ToolSendFileGroup, family, "", ""}, SendFacts{}, "group_unknown"},
		{"a picture where only admins write", SendRequest{ToolSendFileGroup, family, "", ""}, SendFacts{GroupKnown: true, Group: link.GroupFacts{Member: true, Announce: true}}, "group_read_only"},
		{"the text with a picture at its longest", SendRequest{ToolSendFileDirect, anna, "", strings.Repeat("x", 1024)}, direct, ""},
		{"the text with a picture too long", SendRequest{ToolSendFileDirect, anna, "", strings.Repeat("x", 1025)}, direct, "text_too_long"},
		{"a picture counts against the limit", SendRequest{ToolSendFileDirect, anna, "", ""}, SendFacts{OtherHasWritten: true, SentLastHour: 5, NextFree: t0}, "send_limit"},

		{"fifth message of the hour", SendRequest{ToolSendDirect, anna, "", "ok"}, SendFacts{OtherHasWritten: true, SentLastHour: 4}, ""},
		{"sixth message of the hour", SendRequest{ToolSendDirect, anna, "", "ok"}, SendFacts{OtherHasWritten: true, SentLastHour: 5, NextFree: t0}, "send_limit"},
		{"the limit counts for groups too", SendRequest{ToolSendGroup, family, "", "ok"}, SendFacts{GroupKnown: true, Group: link.GroupFacts{Member: true}, SentLastHour: 5}, "send_limit"},
	}
	for _, c := range cases {
		chat, fail := CheckSend(c.req, c.f, cfg)
		if code(fail) != c.want {
			t.Errorf("%s: got %q (%v), want %q", c.name, code(fail), fail, c.want)
		}
		if fail == nil && chat != c.req.ChatID {
			t.Errorf("%s: goes to %q, asked for %q", c.name, chat, c.req.ChatID)
		}
		if fail != nil && chat != "" {
			t.Errorf("%s: refused but names a chat %q", c.name, chat)
		}
	}
}

func TestSendFailure(t *testing.T) {
	for code, want := range map[string]struct {
		code      string
		maybeSent bool
	}{
		link.ErrNotWrittenFirst: {"not_written_first", false},
		link.ErrRateLimited:     {"whatsapp_rate_limit", false},
		link.ErrUnknownDelivery: {"unknown_delivery", true},
		link.ErrNotConnected:    {"whatsapp_unreachable", false},
		link.ErrRefused:         {"whatsapp_refused", false},
	} {
		f, maybe := SendFailure(&link.Error{Code: code, Detail: "error 500"})
		if f.Code != want.code || maybe != want.maybeSent {
			t.Errorf("%s: got %s/%v, want %s/%v", code, f.Code, maybe, want.code, want.maybeSent)
		}
		if strings.Contains(f.Message, "whatsmeow") {
			t.Errorf("%s: the sentence names the library: %s", code, f.Message)
		}
	}
	f, _ := SendFailure(&link.Error{Code: link.ErrNotWrittenFirst})
	if !strings.Contains(f.Message, "463") || !strings.Contains(f.Message, "Nothing was sent") {
		t.Errorf("463 reads: %s", f.Message)
	}
}

func TestPairingExpiry(t *testing.T) {
	ttl := 160 * time.Second
	var none *Pairing
	if !none.Expired(t0) || none.NextCode("491701111111", t0) != PairStart {
		t.Fatal("no attempt: a code has to be started")
	}
	p := NewPairing("491701111111", "ABCD-EFGH", t0, ttl)
	if p.Expired(t0.Add(159 * time.Second)) {
		t.Error("expired before its time")
	}
	if !p.Expired(t0.Add(160 * time.Second)) {
		t.Error("not expired at its time")
	}
	if got := p.NextCode("491701111111", t0.Add(60*time.Second)); got != PairReuse {
		t.Errorf("a code with time left is shown again, got %s", got)
	}
	if got := p.NextCode("491701111111", t0.Add(120*time.Second)); got != PairStart {
		t.Errorf("a code with less than %s left is replaced, got %s", MinCodeLife, got)
	}
	if got := p.NextCode("491701111111", t0.Add(200*time.Second)); got != PairStart {
		t.Errorf("an expired code is replaced, got %s", got)
	}
	if got := p.NextCode("491709999999", t0.Add(10*time.Second)); got != PairStart {
		t.Errorf("another number gets its own code, got %s", got)
	}
	// A fresh code on the same connection does not move the end.
	p.Code = "WXYZ-1234"
	if !p.ExpiresAt.Equal(t0.Add(ttl)) {
		t.Error("a fresh code moved the expiry")
	}
	// WhatsApp closing the login connection ends the code at once.
	p.Closed = true
	if !p.Expired(t0.Add(time.Second)) || p.NextCode("491701111111", t0.Add(time.Second)) != PairStart {
		t.Error("a closed login connection still offers its code")
	}
}

func TestCheckPhone(t *testing.T) {
	type want struct {
		digits, shown, dropped string
		noPlus, unusual        bool
	}
	for in, w := range map[string]want{
		// Plus sign, 00, spaces, dashes, dots, slashes and brackets.
		"+49 171 2345678":           {digits: "491712345678", shown: "+49 171 2345678"},
		"0049 171 2345678":          {digits: "491712345678", shown: "+49 171 2345678"},
		"+49-171-2345678":           {digits: "491712345678", shown: "+49 171 2345678"},
		"+49 (171) 234.56/78":       {digits: "491712345678", shown: "+49 171 2345678"},
		"  +491712345678  ":         {digits: "491712345678", shown: "+49 171 2345678"},
		"(+49) 171 2345678":         {digits: "491712345678", shown: "+49 171 2345678"},
		"+49\u00a0171\u00a02345678": {digits: "491712345678", shown: "+49 171 2345678"},
		" +1 (415) 555 0100":        {digits: "14155550100", shown: "+1 415-555-0100"},
		// The 0 that is only dialled inside the country, left in after the
		// country code: dropped, and said.
		"+49 0171 2345678":   {digits: "491712345678", shown: "+49 171 2345678", dropped: "0"},
		"+49 (0)171 2345678": {digits: "491712345678", shown: "+49 171 2345678", dropped: "0"},
		"0049 0171 2345678":  {digits: "491712345678", shown: "+49 171 2345678", dropped: "0"},
		"+43 0664 1234567":   {digits: "436641234567", shown: "+43 664 1234567", dropped: "0"},
		"+44 07911 123456":   {digits: "447911123456", shown: "+44 7911 123456", dropped: "0"},
		"+33 06 12 34 56 78": {digits: "33612345678", shown: "+33 6 12 34 56 78", dropped: "0"},
		"+41 079 123 45 67":  {digits: "41791234567", shown: "+41 79 123 45 67", dropped: "0"},
		"+31 06 12345678":    {digits: "31612345678", shown: "+31 6 12345678", dropped: "0"},
		// Other countries' prefixes for calls inside the country.
		"+7 8 912 345 67 89": {digits: "79123456789", shown: "+7 912 345-67-89", dropped: "8"},
		"+36 06 20 123 4567": {digits: "36201234567", shown: "+36 20 123 4567", dropped: "06"},
		// Italy keeps its 0: it is part of the number.
		"+39 02 12345678": {digits: "390212345678", shown: "+39 02 1234 5678"},
		// No plus, but a country code and a number in use there.
		"49 171 2345678":  {digits: "491712345678", shown: "+49 171 2345678", noPlus: true},
		"49 0171 2345678": {digits: "491712345678", shown: "+49 171 2345678", noPlus: true, dropped: "0"},
		// A length the country has, in no range in use: taken, and marked.
		"+49 171 23456": {digits: "4917123456", shown: "+49 17123456", unusual: true},
	} {
		p, problem := CheckPhone(in)
		if problem != nil {
			t.Errorf("CheckPhone(%q) refused: %s", in, problem.Code)
			continue
		}
		if p.Digits != w.digits || p.Shown != w.shown || p.Dropped != w.dropped || p.NoPlus != w.noPlus || p.Unusual != w.unusual {
			t.Errorf("CheckPhone(%q) = %+v, want %+v", in, p, w)
		}
		if strings.HasPrefix(p.Digits, "0") || strings.Trim(p.Digits, "0123456789") != "" {
			t.Errorf("CheckPhone(%q): %q is not what WhatsApp is asked with", in, p.Digits)
		}
	}
	for in, code := range map[string]string{
		"":                       PhoneNoNumber,
		"anna":                   PhoneNoNumber,
		"+49 171 2345678 x":      PhoneNoNumber,
		"+49 171 +2345678":       PhoneNoNumber,
		"0171 2345678":           PhoneNational, // no country code
		"(0171) 2345678":         PhoneNational,
		"171 2345678":            PhoneNoPlus, // no country code and no 0 either
		"1712345678":             PhoneNoPlus,
		"+0171 2345678":          PhoneCountry,
		"000171 2345678":         PhoneCountry,
		"+999 123456789":         PhoneCountry,
		"+49 17":                 PhoneShort,
		"12345":                  PhoneShort,
		"+1 415 555 010":         PhoneShort,
		"+1 415 555 01000":       PhoneLong,
		"+49 171 23456789012345": PhoneLong,
	} {
		p, problem := CheckPhone(in)
		if problem == nil {
			t.Errorf("CheckPhone(%q) was taken as %+v", in, p)
			continue
		}
		if problem.Code != code {
			t.Errorf("CheckPhone(%q) refused as %s, want %s", in, problem.Code, code)
		}
		if problem.Words == nil || problem.Words.EN == "" || problem.Words.DE == "" || !strings.Contains(problem.Words.EN, PhoneExample) || !strings.Contains(problem.Words.DE, PhoneExample) {
			t.Errorf("CheckPhone(%q): the sentence does not say how to write it in both languages: %+v", in, problem.Words)
		}
	}
}

func TestPhoneNotesSayWhatWasChanged(t *testing.T) {
	said := func(in string) (en, de string) {
		p, problem := CheckPhone(in)
		if problem != nil {
			t.Fatalf("%q refused", in)
		}
		for _, n := range PhoneNotes(p) {
			en, de = en+n.EN+" ", de+n.DE+" "
		}
		return en, de
	}
	if en, de := said("+49 171 2345678"); en != "" || de != "" {
		t.Errorf("a number written right is commented: %q", en)
	}
	if en, de := said("+49 0171 2345678"); !strings.Contains(en, "after the country code +49") || !strings.Contains(en, "left it out") || !strings.Contains(de, "weggelassen") {
		t.Errorf("dropped 0: %q %q", en, de)
	}
	if en, de := said("49 171 2345678"); !strings.Contains(en, "without +") || !strings.Contains(en, "49 as the country code") || !strings.Contains(de, "ohne +") {
		t.Errorf("no plus: %q %q", en, de)
	}
	if en, de := said("+49 171 23456"); !strings.Contains(en, "Careful") || !strings.Contains(de, "Achtung") {
		t.Errorf("unusual: %q %q", en, de)
	}
}

func TestStopSentences(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range []link.StopReason{link.LoggedOut, link.PhoneGone, link.Banned, link.TempBanned, link.Replaced, link.Outdated, link.Refused, link.Unlinked} {
		w := StopWords(r, t0.Add(6*time.Hour))
		for _, s := range []string{w.EN, w.DE} {
			// The server shows 300 characters of it.
			if s == "" || seen[s] || len([]rune(s)) > 300 {
				t.Errorf("%s: no sentence of its own, or too long: %q", r, s)
			}
			seen[s] = true
		}
	}
	until := t0.Add(6 * time.Hour)
	if w := StopWords(link.TempBanned, until); !strings.Contains(w.EN, "2026-12-19T16:00:00Z") || !strings.Contains(w.DE, "2026-12-19T16:00:00Z") {
		t.Errorf("the temporary ban does not say until when: %+v", w)
	}
	// What the server is told, in its words.
	for r, want := range map[link.StopReason]string{
		link.LoggedOut: "removed", link.PhoneGone: "logged_out", link.Banned: "banned", link.TempBanned: "temporarily_banned",
		link.Replaced: "other", link.Outdated: "other", link.Refused: "other", link.Unlinked: "other",
	} {
		if g := Gone(r, time.Time{}, t0); g.Reason != want || !g.Until.IsZero() {
			t.Errorf("Gone(%s) = %+v", r, g)
		}
	}
	// A ban that is still running is a pause with its end; once it is over
	// the person is asked, and nothing resumes by itself.
	if g := Gone(link.TempBanned, until, t0); !g.Until.Equal(until) {
		t.Errorf("a running ban has no end: %+v", g)
	}
	if g := Gone(link.TempBanned, until, until.Add(time.Minute)); !g.Until.IsZero() {
		t.Errorf("a ban that is over is still a pause: %+v", g)
	}
	for r, want := range map[link.StopReason]bool{
		link.LoggedOut: true, link.PhoneGone: true, link.Banned: true, link.Unlinked: true,
		link.TempBanned: false, link.Replaced: false, link.Outdated: false, link.Refused: false,
	} {
		if WipesContent(r) != want {
			t.Errorf("WipesContent(%s) = %v", r, !want)
		}
	}
}
