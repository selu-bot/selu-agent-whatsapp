package session

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"selu-agent-whatsapp/internal/contract"
	"selu-agent-whatsapp/internal/link"
	"selu-agent-whatsapp/internal/rules"
)

// ------------------------------------------------------------ pairing log
//
// Linking writes one line per thing that happens, so that an attempt that
// fails can be read afterwards:
//
//	pairing event=code_issued attempt=5f0c8a3e-… login=2 valid_s=160
//
// attempt is the server's name for the attempt to connect (its "session",
// which the server's own log line carries too); login numbers the login
// connections this container opened, so the lines of one code can be told
// from those of the next.  A line never holds the phone number, the code, a
// name or a text: every value is a word of the skill's, a number it
// counted, or a code of WhatsApp's.

// Events of the pairing log.
const (
	evStarted       = "link_started"        // the server began an attempt; state says what it found
	evNumberChecked = "number_checked"      // a number was typed; result says how it was read
	evNumberOK      = "number_confirmed"    // the person said yes to the number shown back
	evCodeRequested = "code_requested"      // WhatsApp is asked for a code
	evCodeIssued    = "code_issued"         // WhatsApp gave one; valid_s is how long it is good for
	evCodeShown     = "code_shown_again"    // the code there is was shown again, nothing was asked
	evRefreshAsked  = "code_refresh_asked"  // the phone asked for another code
	evRefreshFailed = "code_refresh_failed" // … and it could not be had
	evCodeEntered   = "code_entry_arrived"  // what the person typed on the phone reached the skill
	evCompleted     = "pairing_completed"   // linked
	evFailed        = "pairing_failed"      // the attempt ended; reason is the failure code
	evClosed        = "connection_closed"   // the login connection was closed; by says who did it
	evPasskey       = "passkey_requested"   // WhatsApp wants a passkey
	evRefused       = "whatsapp_refused"    // WhatsApp refused a request; status and text are its own
	evSignal        = "whatsapp_signal"     // WhatsApp ended or refused the login connection
	evCancel        = "cancel_received"     // the server said cancel (the person, or leaving the screen)
	evNumberAgain   = "number_shown_again"  // a code ended unused and the number is shown back again; why says which case
)

// Who closed a login connection.
const (
	byCancel     = "cancel"         // the server's cancel
	byNewSubmit  = "new_submit"     // a number was submitted again and a new attempt replaced this one
	byNewCode    = "new_code_asked" // a new code was asked for with too little time left on this one
	byExpiry     = "expiry"         // the code ran out
	byCompletion = "completion"     // linked: the library goes on with the linked connection
	byShutdown   = "shutdown"       // the container stops
	byWhatsApp   = "whatsapp"       // WhatsApp closed it
	byFailure    = "request_failed" // the request for a code failed
	byUnlink     = "unlink"         // the person disconnected the skill
	byStopped    = "link_stopped"   // WhatsApp stopped the link for good
)

// Failure codes: the "reason_code" of a failed step, and the reason of a
// pairing_failed line.
const (
	reasonCancelled      = "cancelled"
	reasonCodeExpired    = "code_expired"
	reasonTooManyCodes   = "too_many_codes"        // WhatsApp answered 429
	reasonRefused        = "whatsapp_refused_"     // + the status WhatsApp answered, or "unknown"
	reasonUnreachable    = "whatsapp_unreachable"  // no connection to WhatsApp
	reasonNoLoginOffer   = "no_login_offer"        // connected, but WhatsApp offered no login in time
	reasonNoCodeInTime   = "no_code_in_time"       // the request for a code was not answered in time
	reasonConnectionLost = "connection_lost"       // the connection dropped during the request
	reasonUnexpected     = "unexpected_answer"     // WhatsApp answered in a form the library does not know
	reasonUnready        = "pairing_unready"       // no login connection to ask on
	reasonPasskey        = "passkey_required"      // WhatsApp wants a passkey
	reasonPasskeyFailed  = "passkey_failed"        // the passkey step itself failed
	reasonNotCompleted   = "pairing_not_completed" // the code was accepted, linking failed after it
	reasonEnteredNoLink  = "code_entered_no_link"  // what was typed on the phone arrived, and no link followed
	reasonLink           = "link_"                 // + why the link is stopped ("link_outdated", …)
)

// failure is why an attempt can't go on: its code, the sentence for the
// person, and whether trying again can help.
type failure struct {
	code  string
	words *contract.Words
	retry bool
}

func (f *failure) step() contract.Step { return contract.Failed(f.code, f.words, f.retry) }

// logWord makes a value fit for a log line: one word of letters, digits
// and a few signs.
func logWord(v string) string {
	if v == "" {
		return "none"
	}
	out := make([]rune, 0, len(v))
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-', r == '.', r == '#':
			out = append(out, r)
		default:
			out = append(out, '_')
		}
		if len(out) == 64 {
			break
		}
	}
	return string(out)
}

// note writes one line of the pairing log.  fields are names and values in
// turn.  Every value but the attempt goes through link.Scrub, so a run of
// digits long enough to be a phone number can't be written even by
// mistake.  It takes no lock.
func (s *Session) note(event string, fields ...string) {
	attempt, _ := s.noted.Load().(string)
	var line strings.Builder
	fmt.Fprintf(&line, "pairing event=%s attempt=%s", logWord(event), logWord(attempt))
	for i := 0; i+1 < len(fields); i += 2 {
		fmt.Fprintf(&line, " %s=%s", logWord(fields[i]), logWord(link.Scrub(fields[i+1])))
	}
	log.Print(line.String())
	s.trail.write(time.Now(), line.String())
}

func (s *Session) loginOf(p *rules.Pairing) string {
	if p == nil {
		return ""
	}
	return strconv.Itoa(p.Login)
}

// ---------------------------------------------------------------- linking

// How long a code that ran out is remembered, so that "Get a new one" still
// knows the number.  The server gives one attempt 20 minutes.
const pairingKept = 20 * time.Minute

// How long the link may take to follow once what the person typed on the
// phone has arrived.  It follows within seconds or not at all.
const enteredWait = 40 * time.Second

// Why the number is shown back again after a code ended unused.
const (
	againNothingCame = "nothing_came" // nothing came from the phone while the code was good
	againNotTaken    = "not_taken"    // the phone was heard from, and the code was not taken
)

// The longest disconnect may take: the server waits 20 seconds for it.
const disconnectLimit = 15 * time.Second

func (s *Session) noticeWords() *contract.Words {
	accept := contract.W(
		"If you enter your number and go on, you accept this.",
		"Wenn du deine Nummer eingibst und weitermachst, bist du damit einverstanden.")
	return contract.W(
		notice(noticeEN, "\n\n", s.cfg.DeviceName)+"\n\n"+accept.EN,
		notice(noticeDE, "\n\n", s.cfg.DeviceName)+"\n\n"+accept.DE)
}

// Names of the fields of the two input steps.
const (
	fieldPhone      = "phone"      // the number, under the notice
	fieldCorrection = "correction" // another number, where the one shown back is wrong
)

// noticeStep asks for the phone number under the notice.  problem says
// what was wrong with the number typed before, if anything was.
func (s *Session) noticeStep(problem *contract.Words) contract.Step {
	text := s.noticeWords()
	if problem != nil {
		text = contract.W(problem.EN+"\n\n"+text.EN, problem.DE+"\n\n"+text.DE)
	}
	return contract.Step{
		State: contract.StateInput,
		Title: contract.W("Before you link WhatsApp", "Bevor du WhatsApp verknüpfst"),
		Text:  text,
		Fields: []contract.Field{{
			Name:     fieldPhone,
			Type:     "phone",
			Label:    contract.W("Phone number of your WhatsApp account", "Telefonnummer deines WhatsApp-Kontos"),
			Hint:     contract.W("With country code, for example "+rules.PhoneExample, "Mit Ländervorwahl, zum Beispiel "+rules.PhoneExample),
			Required: true,
		}},
	}
}

// confirmStep shows the number back in its international form, with what
// was changed in it, before WhatsApp is asked for anything.  The server
// has no step that only asks yes or no, so this is an input step with one
// field that may stay empty: going on with it empty is the yes, and a
// number typed into it is the way back to correct the one shown.
//
// again is why it is shown once more after a code ended unused ("" the
// first time): the step then says what happened to that code and what to
// check, and going on gets the next code for the number, or for another.
func (s *Session) confirmStep(p rules.Phone, again string) contract.Step {
	life := spell(s.cfg.PairCodeTTL)
	title := contract.W("Is this your number: "+p.Shown+"?", "Ist das deine Nummer: "+p.Shown+"?")
	var en, de []string
	switch again {
	case againNothingCame:
		title = contract.W("No code arrived. Is this your number: "+p.Shown+"?", "Kein Code angekommen. Ist das deine Nummer: "+p.Shown+"?")
		en = []string{
			"That code is over, and WhatsApp passed nothing on that was typed on a phone for it. Nothing was linked.",
			p.Shown,
			"If WhatsApp said it didn't work, the number is the most likely reason: a code works only in the WhatsApp account that uses exactly this number. " +
				"WhatsApp shows the number of your account under Settings, when you tap your name at the top. It can be another number than the one of the SIM card in the phone.",
			"If the time ran out: a code is good for " + life.EN + ". It helps to open WhatsApp > Settings > Linked devices > Link a device > \"Link with phone number instead\" first and to come back here for the code then.",
		}
		de = []string{
			"Dieser Code ist vorbei, und WhatsApp hat nichts weitergegeben, was dafür auf einem Handy eingegeben wurde. Es wurde nichts verbunden.",
			p.Shown,
			"Wenn WhatsApp gemeldet hat, dass es nicht geklappt hat, liegt es am ehesten an der Nummer: Ein Code funktioniert nur in dem WhatsApp-Konto, das genau diese Nummer nutzt. " +
				"WhatsApp zeigt die Nummer deines Kontos unter Einstellungen, wenn du oben auf deinen Namen tippst. Sie kann eine andere sein als die der SIM-Karte im Handy.",
			"Wenn die Zeit nicht gereicht hat: Ein Code gilt " + life.DE + ". Es hilft, zuerst WhatsApp > Einstellungen > Verknüpfte Geräte > Gerät hinzufügen > „Stattdessen mit Telefonnummer verknüpfen“ zu öffnen und dann für den Code hierher zurückzukommen.",
		}
	case againNotTaken:
		title = contract.W("WhatsApp did not take that code. Get a new one for "+p.Shown+"?", "WhatsApp hat den Code nicht angenommen. Neuen für "+p.Shown+" holen?")
		en = []string{
			"WhatsApp passed on what was typed on the phone, so the number is the right one, but the code was not taken or came too late. Nothing was linked.",
			p.Shown,
			"Go on to get a new code, and type exactly the 8 characters shown then. Every code works once and for " + life.EN + "; a code from before never works again.",
		}
		de = []string{
			"WhatsApp hat weitergegeben, was auf dem Handy eingegeben wurde, die Nummer stimmt also, aber der Code wurde nicht angenommen oder kam zu spät. Es wurde nichts verbunden.",
			p.Shown,
			"Mach weiter, um einen neuen Code zu holen, und gib genau die 8 Zeichen ein, die dann gezeigt werden. Jeder Code funktioniert einmal und " + life.DE + " lang; ein früherer Code funktioniert nie wieder.",
		}
	default:
		en = []string{
			p.Shown,
			"Is this the number of the WhatsApp account you want to link? The code I get next is made for exactly this number and works on no other phone. " +
				"WhatsApp shows the number of your account under Settings, when you tap your name at the top.",
		}
		de = []string{
			p.Shown,
			"Ist das die Nummer des WhatsApp-Kontos, das du verbinden möchtest? Der Code, den ich als Nächstes hole, gilt genau für diese Nummer und funktioniert auf keinem anderen Handy. " +
				"WhatsApp zeigt die Nummer deines Kontos unter Einstellungen, wenn du oben auf deinen Namen tippst.",
		}
	}
	for _, n := range rules.PhoneNotes(p) {
		en, de = append(en, n.EN), append(de, n.DE)
	}
	en = append(en, "If it is right, go on. If it is wrong, write the right number into the field below and go on: I'll show it to you again before I ask WhatsApp for a code.")
	de = append(de, "Stimmt sie, mach weiter. Stimmt sie nicht, schreib die richtige Nummer in das Feld unten und mach weiter: Ich zeige sie dir noch einmal, bevor ich WhatsApp nach einem Code frage.")
	return contract.Step{
		State: contract.StateInput,
		Title: title,
		Text:  contract.W(strings.Join(en, "\n\n"), strings.Join(de, "\n\n")),
		Fields: []contract.Field{{
			Name:  fieldCorrection,
			Type:  "phone",
			Label: contract.W("Another number, only if this one is wrong", "Andere Nummer, nur falls diese falsch ist"),
			Hint: contract.W(
				"Leave this empty if the number above is right. With country code, for example "+rules.PhoneExample,
				"Lass das leer, wenn die Nummer oben stimmt. Mit Ländervorwahl, zum Beispiel "+rules.PhoneExample),
			Required: false,
		}},
	}
}

// spell says a time span in words: "2 minutes 40 seconds".
func spell(d time.Duration) *contract.Words {
	minutes, seconds := int(d/time.Minute), int(d%time.Minute/time.Second)
	part := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return strconv.Itoa(n) + " " + many
	}
	var en, de []string
	if minutes > 0 {
		en, de = append(en, part(minutes, "minute", "minutes")), append(de, part(minutes, "Minute", "Minuten"))
	}
	if seconds > 0 || minutes == 0 {
		en, de = append(en, part(seconds, "second", "seconds")), append(de, part(seconds, "Sekunde", "Sekunden"))
	}
	return contract.W(strings.Join(en, " "), strings.Join(de, " "))
}

// shownCode is a pairing code as it is shown: the 8 characters to type,
// without the dash the library puts in the middle.  The phone's field takes
// 8 characters, and a client that copies the code copies what is shown.
func shownCode(code string) string { return strings.ReplaceAll(code, "-", "") }

func (s *Session) codeStep(p *rules.Pairing) contract.Step {
	life := spell(s.cfg.PairCodeTTL)
	title := contract.W("Type this code on your phone", "Gib diesen Code auf deinem Handy ein")
	en := "On the phone, open WhatsApp > Settings > Linked devices > Link a device > \"Link with phone number instead\" and type these 8 characters. " +
		"WhatsApp may also show a notification that leads there. The link will appear there as \"" + s.cfg.DeviceName + "\".\n\n"
	de := "Öffne auf dem Handy WhatsApp > Einstellungen > Verknüpfte Geräte > Gerät hinzufügen > „Stattdessen mit Telefonnummer verknüpfen“ und gib diese 8 Zeichen ein. " +
		"Es kann sein, dass WhatsApp auch eine Mitteilung zeigt, die dorthin führt. Die Verbindung erscheint dort als „" + s.cfg.DeviceName + "“.\n\n"
	if p.Renewed > 0 {
		title = contract.W("New code: WhatsApp did not take the last one", "Neuer Code: WhatsApp hat den letzten nicht angenommen")
		en = "WhatsApp did not take the code that was typed and asked for a new one. Type this one; the one before no longer works.\n\n" + en
		de = "WhatsApp hat den eingegebenen Code nicht angenommen und einen neuen verlangt. Gib diesen ein; der vorige funktioniert nicht mehr.\n\n" + de
	}
	return contract.Step{
		State: contract.StateShow,
		Title: title,
		Text: contract.W(
			en+"You can switch to WhatsApp on this same phone: the code stays good while you are there. "+
				"There is only ever one code that works. This one is good for at most "+life.EN+". "+
				"If you cancel here, close this step or ask for a new code, the code shown here stops working at once, even if its time is not up: "+
				"after asking for a new one, type only the new one.\n\n"+
				"If WhatsApp says it didn't work, come back here: this step then says what happened and how to go on.",
			de+"Du kannst auf demselben Handy zu WhatsApp wechseln: Der Code bleibt gültig, während du dort bist. "+
				"Es funktioniert immer nur ein Code. Dieser gilt höchstens "+life.DE+". "+
				"Wenn du hier abbrichst, diesen Schritt schließt oder einen neuen Code anforderst, funktioniert der hier gezeigte Code sofort nicht mehr, auch wenn seine Zeit noch nicht um ist: "+
				"Gib nach dem Anfordern nur noch den neuen ein.\n\n"+
				"Wenn WhatsApp meldet, dass es nicht geklappt hat, komm hierher zurück: Dieser Schritt sagt dann, was passiert ist und wie es weitergeht."),
		Code:       shownCode(p.Code),
		ExpiresAt:  contract.Time(p.ExpiresAt),
		CanRefresh: true,
		PollAfterS: 2,
	}
}

func (s *Session) doneStep() contract.Step {
	return contract.Step{
		State:   contract.StateDone,
		Account: s.ln.Account(),
		Text: contract.W(
			"WhatsApp is linked. On the phone it appears under Linked devices as \""+s.cfg.DeviceName+"\".",
			"WhatsApp ist verbunden. Auf dem Handy erscheint es unter „Verknüpfte Geräte“ als „"+s.cfg.DeviceName+"“."),
	}
}

var (
	wordsStartAgain = contract.W(
		"The code ran out without being used. Start again to get a new one.",
		"Der Code ist abgelaufen, ohne benutzt zu werden. Fang noch einmal an, um einen neuen zu bekommen.")
	wordsUnreachable = contract.W(
		"WhatsApp could not be reached to get a code. Try again later.",
		"WhatsApp war nicht erreichbar, um einen Code zu holen. Versuch es später noch einmal.")
	wordsConnectionLost = contract.W(
		"The connection to WhatsApp dropped while the code was being fetched. Nothing was linked. Try again.",
		"Die Verbindung zu WhatsApp ist abgerissen, während der Code geholt wurde. Es wurde nichts verbunden. Versuch es noch einmal.")
	wordsTooManyCodes = contract.W(
		"WhatsApp says too many codes were asked for. Wait a while before trying again.",
		"WhatsApp meldet, dass zu viele Codes angefragt wurden. Warte eine Weile, bevor du es noch einmal versuchst.")
	wordsUnexpected = contract.W(
		"WhatsApp answered the request for a code in a way this version of the skill does not understand. Nothing was linked. The skill probably needs an update.",
		"WhatsApp hat auf die Anfrage nach einem Code so geantwortet, wie diese Version des Skills es nicht versteht. Es wurde nichts verbunden. Der Skill braucht vermutlich ein Update.")
	wordsNumberAgain = contract.W(
		"I no longer have the number you typed. Enter it again.",
		"Ich habe die Nummer, die du eingegeben hast, nicht mehr. Gib sie noch einmal ein.")
	wordsStopped       = contract.W("Stopped. Nothing was linked.", "Abgebrochen. Es wurde nichts verbunden.")
	wordsEnteredNoLink = contract.W(
		"WhatsApp passed on the code that was typed on the phone, but no link followed. Nothing was linked. "+
			"Most often the code typed was not the one shown last. Try again and type the 8 characters exactly as they are shown. If it keeps happening, the skill probably needs an update.",
		"WhatsApp hat den auf dem Handy eingegebenen Code weitergegeben, aber es kam keine Verbindung zustande. Es wurde nichts verbunden. "+
			"Meist war der eingegebene Code nicht der zuletzt gezeigte. Versuch es noch einmal und gib die 8 Zeichen genau so ein, wie sie gezeigt werden. Passiert es immer wieder, braucht der Skill vermutlich ein Update.")
)

// wordsRefused is the sentence for a request WhatsApp refused with a
// status.  WhatsApp does not say what it refused, so neither does the
// sentence: for a 400 it names the causes that are known, for anything
// else only the status.
func (s *Session) wordsRefused(status int) *contract.Words {
	switch {
	case status == 400:
		return contract.W(
			"WhatsApp refused the request for a code and did not say why (status 400). Nothing was linked. "+
				"Known causes are a phone number WhatsApp does not accept and the name the link would appear under (\""+s.cfg.DeviceName+"\"). "+
				"Check the number and try again; if it keeps happening, the skill needs an update.",
			"WhatsApp hat die Anfrage nach einem Code abgelehnt und nicht gesagt, warum (Status 400). Es wurde nichts verbunden. "+
				"Bekannte Gründe sind eine Telefonnummer, die WhatsApp nicht annimmt, und der Name, unter dem die Verbindung erscheinen würde („"+s.cfg.DeviceName+"“). "+
				"Prüf die Nummer und versuch es noch einmal; passiert es immer wieder, braucht der Skill ein Update.")
	case status > 0:
		n := strconv.Itoa(status)
		return contract.W(
			"WhatsApp refused the request for a code and did not say why (status "+n+"). Nothing was linked. Try again later; if it keeps happening, the skill needs an update.",
			"WhatsApp hat die Anfrage nach einem Code abgelehnt und nicht gesagt, warum (Status "+n+"). Es wurde nichts verbunden. Versuch es später noch einmal; passiert es immer wieder, braucht der Skill ein Update.")
	}
	return contract.W(
		"WhatsApp refused the request for a code and did not say why. Nothing was linked. Try again later; if it keeps happening, the skill needs an update.",
		"WhatsApp hat die Anfrage nach einem Code abgelehnt und nicht gesagt, warum. Es wurde nichts verbunden. Versuch es später noch einmal; passiert es immer wieder, braucht der Skill ein Update.")
}

// codeFailure says what a failed request for a code means: the failure
// code and the sentence.  A refusal by WhatsApp is written to the log with
// the status and the word WhatsApp gave.  The library's own text of the
// error is not used anywhere: it can quote the request.
func (s *Session) codeFailure(err error, login string) *failure {
	var le *link.Error
	if !errors.As(err, &le) {
		le = &link.Error{Code: link.ErrUnexpectedAnswer}
	}
	switch le.Code {
	case link.ErrRateLimited, link.ErrRefused:
		status := "unknown"
		if le.Status > 0 {
			status = strconv.Itoa(le.Status)
		}
		s.note(evRefused, "login", login, "status", status, "text", le.Detail)
		if le.Code == link.ErrRateLimited {
			return &failure{reasonTooManyCodes, wordsTooManyCodes, true}
		}
		return &failure{reasonRefused + status, s.wordsRefused(le.Status), true}
	case link.ErrPhoneInvalid:
		return &failure{rules.PhoneNoNumber, rules.PhoneWords(rules.PhoneNoNumber), true}
	case link.ErrNotConnected:
		return &failure{reasonUnreachable, wordsUnreachable, true}
	case link.ErrNoLoginOffer:
		return &failure{reasonNoLoginOffer, wordsUnreachable, true}
	case link.ErrNoAnswer:
		return &failure{reasonNoCodeInTime, wordsUnreachable, true}
	case link.ErrConnectionLost:
		return &failure{reasonConnectionLost, wordsConnectionLost, true}
	case link.ErrPairingUnready:
		return &failure{reasonUnready, wordsUnreachable, true}
	}
	return &failure{reasonUnexpected, wordsUnexpected, true}
}

// Link answers the connect tool: one step of the connect step the server
// leads the person through.  Everything a person can act on is a step; an
// error is only what the server asked for wrongly.
func (s *Session) Link(ctx context.Context, c contract.ConnectCall) (any, error) {
	// The log names the attempt the server is leading.  A cancel may be
	// for an older one and names nothing.
	if c.Attempt != "" && c.Action != contract.ActionCancel && c.Action != contract.ActionDisconnect {
		s.noted.Store(c.Attempt)
	}
	switch c.Action {
	case contract.ActionStart:
		return s.linkStart(ctx, c.Attempt), nil
	case contract.ActionSubmit:
		return s.linkSubmit(ctx, c.Values), nil
	case contract.ActionPoll:
		return s.linkPoll(), nil
	case contract.ActionRefresh:
		s.mu.Lock()
		s.expirePairing(s.now())
		p, pending, again := s.pairing, s.pending, s.again
		s.mu.Unlock()
		switch {
		case p != nil:
			return s.linkCode(ctx, p.Phone, true), nil
		case again != "" && pending != nil:
			// Asked from a screen that still shows the code that ended:
			// a new code for the number is what is meant.
			s.mu.Lock()
			s.pending, s.again = nil, ""
			s.mu.Unlock()
			return s.linkCode(ctx, pending.Digits, true), nil
		}
		return s.linkPoll(), nil
	case contract.ActionCancel:
		s.linkCancel(c.Attempt)
		return contract.Failed(reasonCancelled, wordsStopped, true), nil
	case contract.ActionDisconnect:
		return s.Unlink(ctx), nil
	}
	return nil, contract.Fail("unknown_action", "Unknown action of the connect step: %s.", c.Action)
}

// linkStart begins an attempt: a link that is still there is taken up
// again, which is the only way a stopped link ever is, and only because
// the person asked.  Otherwise the notice is shown with the field for the
// number.  WhatsApp is not contacted for a new link before the number was
// submitted and confirmed.
func (s *Session) linkStart(ctx context.Context, attempt string) contract.Step {
	reason, until := s.stopReason()
	switch {
	case reason == link.Outdated:
		s.note(evStarted, "state", "stopped_"+string(reason))
		return contract.Failed(reasonLink+string(reason), rules.StopWords(reason, until), false)
	case reason == link.TempBanned && !until.IsZero() && s.now().Before(until):
		s.note(evStarted, "state", "stopped_"+string(reason))
		return contract.Failed(reasonLink+string(reason), rules.StopWords(reason, until), false)
	}
	if s.ln.Linked() && (reason == link.NeverStopped || reason == link.TempBanned || reason == link.Replaced || reason == link.Refused) {
		s.mu.Lock()
		s.setStop(link.NeverStopped, time.Time{}, "")
		s.mu.Unlock()
		s.connect(ctx, s.cfg.ConnectWait)
		err := s.usable()
		if err == nil {
			s.note(evStarted, "state", "already_linked")
			return s.doneStep()
		}
		if gone, ok := contract.AsGone(err); ok && s.ln.Linked() {
			// WhatsApp stopped it again; the link itself is still there.
			again, _ := s.stopReason()
			s.note(evStarted, "state", "stopped_"+string(again))
			return contract.Failed(reasonLink+string(again), gone.Text, true)
		}
		// The link turned out to be gone: a new one is made.
	}
	s.mu.Lock()
	s.attempt = attempt
	s.pending, s.again = nil, ""
	s.mu.Unlock()
	s.note(evStarted, "state", "number_asked")
	return s.noticeStep(nil)
}

// linkSubmit takes what the person typed into an input step.  There are
// two: the number under the notice, and the number shown back.  A number
// is never passed to WhatsApp from the first: it is read, shown back in
// its international form, and only the person's yes to that asks for a
// code.
func (s *Session) linkSubmit(ctx context.Context, values map[string]string) contract.Step {
	if s.ln.Linked() {
		return s.linkPoll()
	}
	s.mu.Lock()
	pending := s.pending
	s.mu.Unlock()

	typed, entered := values[fieldPhone]
	if !entered {
		// The answer to the number shown back.
		if pending == nil {
			s.note(evNumberChecked, "result", "nothing_to_confirm")
			return s.noticeStep(wordsNumberAgain)
		}
		typed = strings.TrimSpace(values[fieldCorrection])
		if typed == "" {
			return s.linkConfirmed(ctx, *pending)
		}
	}
	phone, problem := rules.CheckPhone(typed)
	if problem != nil {
		s.mu.Lock()
		s.pending, s.again = nil, ""
		s.mu.Unlock()
		s.note(evNumberChecked, "result", "refused", "why", problem.Code)
		return s.noticeStep(problem.Words)
	}
	if !entered && phone.Digits == pending.Digits {
		// The same number typed once more is a yes as well.
		return s.linkConfirmed(ctx, *pending)
	}
	s.mu.Lock()
	s.pending, s.again = &phone, ""
	s.mu.Unlock()
	s.note(evNumberChecked, "result", phone.Result(), "plus", strconv.FormatBool(!phone.NoPlus), "corrected", strconv.FormatBool(!entered))
	return s.confirmStep(phone, "")
}

// linkConfirmed is the person's yes to the number shown back.
func (s *Session) linkConfirmed(ctx context.Context, phone rules.Phone) contract.Step {
	s.mu.Lock()
	s.pending, s.again, s.number = nil, "", &phone
	s.mu.Unlock()
	s.note(evNumberOK)
	return s.linkCode(ctx, phone.Digits, false)
}

// linkCode asks WhatsApp for a pairing code for a number that was checked
// and confirmed, and shows it.  fresh is the person asking for another
// code than the one shown.
func (s *Session) linkCode(ctx context.Context, digits string, fresh bool) contract.Step {
	if s.ln.Linked() {
		return s.linkPoll()
	}
	now := s.now()

	// One request at a time; the session's own lock is not held while
	// WhatsApp is asked, so events keep flowing.
	s.linkMu.Lock()
	defer s.linkMu.Unlock()
	s.mu.Lock()
	old := s.pairing
	usable := s.pairFail == nil && old != nil && !old.Expired(now) && old.Phone == digits
	if usable && !fresh && old.NextCode(digits, now) == rules.PairReuse {
		step := s.codeStep(old)
		s.mu.Unlock()
		s.note(evCodeShown, "login", strconv.Itoa(old.Login))
		return step
	}
	// Another code on the login connection that is open ends when that
	// connection does; a new connection gives a code with the full time.
	// Either way the code shown before is dead from here on.
	sameConnection := usable && fresh && old.ExpiresAt.Sub(now) >= rules.MinCodeLife
	replaces := !sameConnection && old.Open()
	number := 0
	if sameConnection {
		number = old.Login
	} else {
		s.logins++
		number = s.logins
		s.pairing = nil
	}
	login := strconv.Itoa(number)
	s.pairFail = nil
	// Going on with the number under the notice is the person's yes to it.
	s.check(s.st.SetMeta(metaNoticeAt, contract.Time(now)))
	s.mu.Unlock()

	opened, connection, trigger := now, "new", "submit"
	if fresh {
		trigger = "refresh"
	}
	if sameConnection {
		opened, connection = old.OpenedAt, "same"
	} else {
		s.ln.Disconnect()
		if replaces {
			by := byNewSubmit
			if fresh {
				by = byNewCode
			}
			s.note(evClosed, "login", strconv.Itoa(old.Login), "by", by)
		}
		opened = s.now()
	}
	s.note(evCodeRequested, "login", login, "connection", connection, "trigger", trigger)
	// The server ends a call of the step after 30 seconds with a sentence
	// of its own; a network that hangs is answered before that, in the
	// skill's words.  A request that is given up ends by itself: it has the
	// same deadline.
	ctx, cancel := context.WithTimeout(ctx, s.cfg.PairWait)
	defer cancel()
	type answer struct {
		code string
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		code, err := s.ln.PairingCode(ctx, digits, s.cfg.DeviceName, sameConnection)
		answered <- answer{code, err}
	}()
	var code string
	var err error
	select {
	case a := <-answered:
		code, err = a.code, a.err
	case <-ctx.Done():
		err = &link.Error{Code: link.ErrNoAnswer, Detail: "no pairing code in time"}
	}
	if err != nil {
		s.mu.Lock()
		s.pairing = nil
		s.mu.Unlock()
		fail := s.codeFailure(err, login)
		detail := ""
		var le *link.Error
		if errors.As(err, &le) {
			detail = le.Detail
		}
		s.note(evFailed, "login", login, "reason", fail.code, "detail", detail)
		// Nothing is left open behind a request that failed.
		s.ln.Disconnect()
		s.note(evClosed, "login", login, "by", byFailure)
		if fail.code == rules.PhoneNoNumber {
			return s.noticeStep(fail.words)
		}
		return fail.step()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setStop(link.NeverStopped, time.Time{}, "")
	p := rules.NewPairing(digits, code, opened, s.cfg.PairCodeTTL)
	p.Login = number
	if old != nil && old.Phone == digits {
		// What is known about the number stays known.
		p.Heard = old.Heard
	}
	s.pairing = p
	s.note(evCodeIssued, "login", login, "valid_s", strconv.Itoa(int(p.ExpiresAt.Sub(s.now()).Round(time.Second)/time.Second)))
	return s.codeStep(p)
}

// linkPoll says where the attempt stands.  It never contacts WhatsApp and
// answers the same step for as long as nothing changed: a code that ran
// out stays the same step, the server's clients count down to its end and
// offer a new one.
func (s *Session) linkPoll() contract.Step {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expirePairing(s.now())
	reason, until := s.stopReason()
	switch {
	case reason != link.NeverStopped:
		return contract.Failed(reasonLink+string(reason), rules.StopWords(reason, until), reason != link.Outdated)
	case s.ln.Linked():
		return s.doneStep()
	case s.pairFail != nil:
		return s.pairFail.step()
	case s.pairing != nil:
		return s.codeStep(s.pairing)
	case s.again != "" && s.pending != nil:
		// The code ended unused: what happened, and the number once more.
		return s.confirmStep(*s.pending, s.again)
	}
	return contract.Failed(reasonCodeExpired, wordsStartAgain, true)
}

// linkCancel gives up a link that is not made yet.  A cancel for another
// attempt than the current one, or after the link was made, changes
// nothing.
func (s *Session) linkCancel(attempt string) {
	s.linkMu.Lock()
	defer s.linkMu.Unlock()
	s.mu.Lock()
	current := attempt == "" || s.attempt == "" || attempt == s.attempt
	p := s.pairing
	if current {
		s.pairing, s.pairFail, s.pending, s.number, s.again, s.attempt = nil, nil, nil, nil, "", ""
	}
	s.mu.Unlock()
	s.note(evCancel, "of", attempt, "current", strconv.FormatBool(current), "code_shown", strconv.FormatBool(p != nil))
	if current && p != nil && !s.ln.Linked() {
		s.ln.Disconnect()
		if p.Open() {
			s.note(evClosed, "login", strconv.Itoa(p.Login), "by", byCancel)
		}
	}
}

// expirePairing ends what can't go on by itself, since the server sends no
// cancel when it restarts and a person who is in WhatsApp sees nothing of
// this skill.  Called with the session's lock held.
//
//   - What was typed on the phone arrived and no link followed in time:
//     the attempt fails, and says so.
//   - A code ran out, or WhatsApp closed its connection: the login
//     connection is closed, and the step becomes the number shown back
//     again, saying whether anything came from the phone for that code.
//     Going on with it gets the next code.  A code that ended is never left
//     on the screen as the step to act on: the only thing it offered was
//     another code for the same number, which is no way on when the number
//     is the reason.
//   - The number shown back again is forgotten once the server's attempt
//     can't be going on any more.
func (s *Session) expirePairing(now time.Time) {
	if s.again != "" && now.Sub(s.againAt) > pairingKept {
		s.pending, s.again = nil, ""
	}
	p := s.pairing
	if p == nil {
		return
	}
	if s.pairFail == nil && !p.Entered.IsZero() && now.Sub(p.Entered) > enteredWait && !s.ln.Linked() {
		s.note(evFailed, "login", strconv.Itoa(p.Login), "reason", reasonEnteredNoLink)
		s.pairFail = &failure{code: reasonEnteredNoLink, words: wordsEnteredNoLink, retry: true}
		// The code is of no use any more.
		if now.Before(p.ExpiresAt) {
			p.ExpiresAt = now
		}
	}
	if !p.Expired(now) {
		return
	}
	wasOpen := p.Open()
	p.HungUp = true
	s.pairing = nil
	if s.pairFail == nil && s.number != nil {
		number := *s.number
		why := againNothingCame
		if p.Heard {
			why = againNotTaken
		}
		s.pending, s.again, s.againAt = &number, why, now
		s.note(evNumberAgain, "login", strconv.Itoa(p.Login), "why", why)
	}
	go func() {
		// A request for a new code is replacing the connection anyway.
		if !s.linkMu.TryLock() {
			return
		}
		defer s.linkMu.Unlock()
		s.mu.Lock()
		still := s.pairing == nil
		s.mu.Unlock()
		if still && !s.ln.Linked() {
			s.ln.Disconnect()
			if wasOpen {
				s.note(evClosed, "login", strconv.Itoa(p.Login), "by", byExpiry)
			}
		}
	}()
}

// Unlink answers the server's disconnect: the linked device is removed at
// WhatsApp and everything the skill kept is deleted.  It is the last call
// that sees the store, which the server wipes afterwards whatever
// happened here.
func (s *Session) Unlink(ctx context.Context) map[string]any {
	ctx, cancel := context.WithTimeout(ctx, disconnectLimit)
	defer cancel()
	s.linkMu.Lock()
	defer s.linkMu.Unlock()
	wasLinked := s.ln.Linked()
	remote := false
	if wasLinked {
		if reason, _ := s.stopReason(); reason == link.NeverStopped {
			s.connect(ctx, min(s.cfg.ConnectWait, disconnectLimit/2))
		}
		var err error
		remote, err = s.ln.Unlink(ctx)
		if err != nil {
			log.Printf("unlink: %s", link.Scrub(err.Error()))
		}
	} else {
		s.ln.Disconnect()
	}
	s.mu.Lock()
	s.onStopped(link.EvStopped{Reason: link.Unlinked})
	// Unlinked on request is not a fault: the state is simply "not linked".
	s.setStop(link.NeverStopped, time.Time{}, "")
	s.attempt = ""
	s.mu.Unlock()
	return map[string]any{"unlinked": true, "removed_at_whatsapp": remote}
}
