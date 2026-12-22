package rules

import (
	"strconv"
	"strings"

	"github.com/nyaruka/phonenumbers"

	"selu-agent-whatsapp/internal/contract"
)

// Phone is a number a person typed, read as an international number.
type Phone struct {
	// Digits is what WhatsApp is asked with: country code and number,
	// nothing else.
	Digits string
	// Shown is the number as the person sees it before a code is asked
	// for: "+49 171 2345678".
	Shown string
	// CountryCode is the country code without the plus: "49".
	CountryCode string
	// Dropped holds the digits that were typed between the country code
	// and the number and are only dialled inside the country (the 0 of
	// "+49 0171 …"); they are not part of Digits.
	Dropped string
	// NoPlus is true when the number came without "+" or "00" in front,
	// so that its first digits were taken as the country code.
	NoPlus bool
	// Unusual is true when the number has a length the country allows but
	// is in no range known to be in use there.
	Unusual bool
}

// Results of CheckPhone, as the log names them.
const (
	PhoneOK       = "ok"
	PhoneDropped  = "trunk_prefix_dropped"
	PhoneUnusual  = "unusual"
	PhoneNoNumber = "not_a_number"
	PhoneNational = "no_country_code"
	PhoneCountry  = "country_code_unknown"
	PhoneShort    = "too_short"
	PhoneLong     = "too_long"
	PhoneNoPlus   = "country_code_not_found"
)

// PhoneProblem says why a number was not taken, as a stable word for the
// log and a sentence that says how to write it.
type PhoneProblem struct {
	Code  string
	Words *contract.Words
}

// Result is the word the log gets for a number that was taken.
func (p Phone) Result() string {
	switch {
	case p.Dropped != "":
		return PhoneDropped
	case p.Unusual:
		return PhoneUnusual
	}
	return PhoneOK
}

// PhoneExample is how a number is to be written, wherever that is said.
const PhoneExample = "+49 171 2345678"

var phoneProblems = map[string]*contract.Words{
	PhoneNoNumber: contract.W(
		"That is not a phone number. Write it with + and the country code, for example "+PhoneExample+".",
		"Das ist keine Telefonnummer. Schreib sie mit + und Ländervorwahl, zum Beispiel "+PhoneExample+"."),
	PhoneNational: contract.W(
		"The number needs its country code. Write + and the country code in place of the 0 at the start, for example "+PhoneExample+" instead of 0171 2345678.",
		"Die Nummer braucht ihre Ländervorwahl. Schreib + und die Ländervorwahl anstelle der 0 am Anfang, zum Beispiel "+PhoneExample+" statt 0171 2345678."),
	PhoneCountry: contract.W(
		"The number does not start with a country code that exists. Write + and the country code first, for example "+PhoneExample+".",
		"Die Nummer beginnt nicht mit einer Ländervorwahl, die es gibt. Schreib zuerst + und die Ländervorwahl, zum Beispiel "+PhoneExample+"."),
	PhoneShort: contract.W(
		"The number is too short for a phone number in that country. Check that no digit is missing, and write it with + and the country code, for example "+PhoneExample+".",
		"Die Nummer ist zu kurz für eine Telefonnummer in diesem Land. Prüf, ob eine Ziffer fehlt, und schreib sie mit + und Ländervorwahl, zum Beispiel "+PhoneExample+"."),
	PhoneLong: contract.W(
		"The number is too long for a phone number in that country. Check that no digit is there twice, and write it with + and the country code, for example "+PhoneExample+".",
		"Die Nummer ist zu lang für eine Telefonnummer in diesem Land. Prüf, ob eine Ziffer doppelt ist, und schreib sie mit + und Ländervorwahl, zum Beispiel "+PhoneExample+"."),
	PhoneNoPlus: contract.W(
		"I can't tell the country code of this number. Write it with + and the country code in front, for example "+PhoneExample+".",
		"Ich erkenne die Ländervorwahl dieser Nummer nicht. Schreib sie mit + und Ländervorwahl davor, zum Beispiel "+PhoneExample+"."),
}

// PhoneWords is the sentence for a number that was not taken.
func PhoneWords(code string) *contract.Words { return phoneProblems[code] }

func phoneProblem(code string) *PhoneProblem {
	return &PhoneProblem{Code: code, Words: phoneProblems[code]}
}

// The longest and shortest an international number is, country code
// included.
const (
	phoneMaxDigits = 15
	phoneMinDigits = 7
)

// CheckPhone reads what a person typed as the number of their WhatsApp
// account.  A plus sign or 00 in front, spaces, dashes, dots, slashes and
// brackets are all fine.  The number needs its country code:
//
//   - "0171 2345678" has none and is refused, with how to write it;
//   - "+49 0171 2345678" and "+49 (0)171 2345678" carry the 0 that is only
//     dialled inside the country: it is dropped, and Dropped says so;
//   - "49 171 2345678" has no plus: it is taken if its first digits are a
//     country code and the rest is a number in use there, and NoPlus says
//     so;
//   - a number that is too short or too long for its country is refused.
//
// Which digits are a country's own prefix, and how long its numbers are,
// comes from the phone number tables of libphonenumber.  A number that
// passes is still only a number that could exist: whether it is the
// person's is what showing it back is for.
func CheckPhone(typed string) (Phone, *PhoneProblem) {
	var digits strings.Builder
	plus := false
	for _, r := range strings.TrimSpace(typed) {
		switch {
		case r >= '0' && r <= '9':
			digits.WriteRune(r)
		case r == '+' && digits.Len() == 0 && !plus:
			plus = true
		case strings.ContainsRune(" -./()\t\u00a0\u2009\u202f\u2011\u2013", r):
		default:
			return Phone{}, phoneProblem(PhoneNoNumber)
		}
	}
	d := digits.String()
	if !plus && strings.HasPrefix(d, "00") {
		d, plus = d[2:], true
	}
	switch {
	case d == "":
		return Phone{}, phoneProblem(PhoneNoNumber)
	case strings.HasPrefix(d, "0") && !plus:
		return Phone{}, phoneProblem(PhoneNational)
	case strings.HasPrefix(d, "0"):
		return Phone{}, phoneProblem(PhoneCountry)
	case len(d) < phoneMinDigits:
		return Phone{}, phoneProblem(PhoneShort)
	}
	number, err := phonenumbers.Parse("+"+d, "")
	if err != nil {
		if !plus {
			return Phone{}, phoneProblem(PhoneNoPlus)
		}
		switch err {
		case phonenumbers.ErrTooShortNSN, phonenumbers.ErrTooShortAfterIDD, phonenumbers.ErrNotANumber:
			return Phone{}, phoneProblem(PhoneShort)
		case phonenumbers.ErrNumTooLong:
			return Phone{}, phoneProblem(PhoneLong)
		}
		return Phone{}, phoneProblem(PhoneCountry)
	}
	valid := phonenumbers.IsValidNumber(number)
	if !plus && !valid {
		// Without a plus the first digits are only a guess at the country
		// code, so the guess has to give a number that is in use.
		return Phone{}, phoneProblem(PhoneNoPlus)
	}
	e164 := strings.TrimPrefix(phonenumbers.Format(number, phonenumbers.E164), "+")
	switch reason := phonenumbers.IsPossibleNumberWithReason(number); {
	case reason == phonenumbers.TOO_SHORT:
		return Phone{}, phoneProblem(PhoneShort)
	case reason == phonenumbers.TOO_LONG || len(e164) > phoneMaxDigits:
		return Phone{}, phoneProblem(PhoneLong)
	case reason == phonenumbers.INVALID_COUNTRY_CODE:
		return Phone{}, phoneProblem(PhoneCountry)
	case reason != phonenumbers.IS_POSSIBLE && reason != phonenumbers.IS_POSSIBLE_LOCAL_ONLY:
		// A length between two that the country has.
		return Phone{}, phoneProblem(PhoneShort)
	}
	p := Phone{
		Digits:      e164,
		Shown:       phonenumbers.Format(number, phonenumbers.INTERNATIONAL),
		CountryCode: strconv.Itoa(int(number.GetCountryCode())),
		NoPlus:      !plus,
		Unusual:     !valid,
	}
	// What was typed between the country code and the number itself.
	if e164 != d && strings.HasPrefix(d, p.CountryCode) && strings.HasPrefix(e164, p.CountryCode) {
		rest, national := d[len(p.CountryCode):], e164[len(p.CountryCode):]
		if strings.HasSuffix(rest, national) {
			p.Dropped = strings.TrimSuffix(rest, national)
		}
	}
	return p, nil
}

// PhoneNotes is what the person is told about the number shown back to
// them, beyond the number itself: what was changed in it and what looks
// wrong with it.  Each is a sentence of its own; there may be none.
func PhoneNotes(p Phone) []*contract.Words {
	var notes []*contract.Words
	if p.Dropped != "" {
		notes = append(notes, contract.W(
			"You wrote "+p.Dropped+" after the country code +"+p.CountryCode+". That is only dialled inside the country, so I left it out.",
			"Du hast nach der Ländervorwahl +"+p.CountryCode+" eine "+p.Dropped+" geschrieben. Die wählt man nur im Inland, deshalb habe ich sie weggelassen."))
	}
	if p.NoPlus {
		notes = append(notes, contract.W(
			"You wrote the number without + in front, so I took "+p.CountryCode+" as the country code.",
			"Du hast die Nummer ohne + davor geschrieben, deshalb habe ich "+p.CountryCode+" als Ländervorwahl genommen."))
	}
	if p.Unusual {
		notes = append(notes, contract.W(
			"Careful: this does not look like a number that is in use in that country. A digit may be missing, doubled or wrong.",
			"Achtung: Das sieht nicht wie eine Nummer aus, die in diesem Land vergeben ist. Vielleicht fehlt eine Ziffer, ist doppelt oder falsch."))
	}
	return notes
}
