// Package contract is the one place where this skill meets the Selu
// server's skill contract for a capability that keeps a link of its own:
// the private store, the connect step, the "link is gone" result, and the
// recipient of a send.  The rest of the code calls this package and knows
// nothing of how the server hands things over.
//
// What the manifest declares for each of them is in manifest.yaml (store,
// sharing, connect, draft / recipient on the send tools, and recipient on
// the delete tool).
//
// # The private store
//
// The server mounts one volume per person at /store and hands the key for
// it over with every call, in context_json, never in the environment and
// never in config_json:
//
//	{ "store": { "path": "/store", "key": "<base64, 32 bytes>" } }
//
// So the store can't be opened when the container starts, only with the
// first call that carries a key (StoreAccess).  The skill does not use the
// key as it comes: it derives its database key from it.  Calls the server
// makes for nobody carry no key and open nothing.
//
// # One container per person
//
// Every call for one person reaches the same container, and no call for
// another person does.  The skill holds one WhatsApp connection per process
// and relies on this.  It checks what it can: a call whose key differs from
// the one the process opened its store with is refused (SameOwner).
//
// # The connect step
//
// The server calls one tool, ConnectTool, which the model never sees, with
// a ConnectCall, and shows the Step it answers.  A failed call ends the
// attempt with a fixed sentence, so everything a person can act on is a
// Step, never an error.  A step that failed carries "reason_code", the
// skill's stable word for why; the server writes it to its log and shows
// it to nobody.
//
// The server knows four kinds of step and no "confirm" among them.  The
// number is shown back as an input step whose one field is not required:
// left empty it is a yes, filled in it is the corrected number.
//
// # The link is gone
//
// A call that finds the link gone answers successfully with the reserved
// top-level key "needs_connecting" (Gone.Result).  The server then stops
// calling for that person and shows one card that leads to linking again.
// Inside the skill it travels as an error value (*Gone).
//
// # The recipient of a send
//
// The send tools declare which argument names the chat ("chat_id") and
// which its name ("chat_name"); the server keeps "just do it" per chat.  A
// send result carries the reserved top-level key "recipient" with the
// chat's real name and, for anything that is not a direct chat, never:
// true (RecipientOf).
//
// delete_sent_message declares a recipient as well, so that the server
// asks for it whatever is set: its key is the message (DeleteArgument) and
// every key is ruled out, so it asks every time and earns nothing.
//
// # A file from the conversation
//
// A tool takes a file of the conversation through the argument
// "attachments" (FileArgument), a list of { "artifact_id": … }: the id the
// model saw when a picture was generated, when the person sent one, or
// when another skill handed over a file.  After the person's yes and just
// before the call, the server sends the file's bytes with the RPC
// UploadInputArtifact and replaces the entry by
//
//	{ "capability_artifact_id": "<what the upload answered>",
//	  "filename": …, "mime_type": …, "size_bytes": … }
//
// A server from before that hand-over existed passes "artifact_id" on as
// it came; the skill then says that the Selu is too old and sends nothing.
//
// The top-level result keys "needs_connecting", "recipient" and
// "changed_by_the_user" are the server's; no result uses them otherwise.
package contract

import (
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// ------------------------------------------------------------------ store

const (
	// StorePathEnv names the environment variable with the store's
	// directory (the path only, never the key).
	StorePathEnv = "SELU_STORE_PATH"
	// DefaultStorePath is where the store is mounted.
	DefaultStorePath = "/store"

	keyLen    = 32
	keyInfo   = "selu-agent-whatsapp store key v1"
	ownerInfo = "selu-agent-whatsapp store owner v1"
)

// Store is where a person's store is and what opens it.
type Store struct {
	Dir string
	// Key is the database key derived from what the server handed in.
	Key [32]byte
	// Owner tells one person's key from another's without being the key.
	Owner string
}

// ErrNoStoreKey means the call carried no key for the store.
var ErrNoStoreKey = errors.New("no store key")

// StoreAccess reads where the store is and its key from a call's
// context_json.  Keys it does not know are ignored.
func StoreAccess(contextJSON []byte) (Store, error) {
	var ctx struct {
		Store struct {
			Path string `json:"path"`
			Key  string `json:"key"`
		} `json:"store"`
	}
	if len(contextJSON) == 0 || json.Unmarshal(contextJSON, &ctx) != nil {
		return Store{}, ErrNoStoreKey
	}
	raw, err := base64.StdEncoding.DecodeString(ctx.Store.Key)
	if err != nil || len(raw) != keyLen {
		return Store{}, ErrNoStoreKey
	}
	dir := ctx.Store.Path
	if dir == "" {
		dir = os.Getenv(StorePathEnv)
	}
	if dir == "" {
		dir = DefaultStorePath
	}
	key, err := hkdf.Key(sha256.New, raw, nil, keyInfo, 32)
	if err != nil {
		return Store{}, err
	}
	owner, err := hkdf.Key(sha256.New, raw, nil, ownerInfo, 8)
	if err != nil {
		return Store{}, err
	}
	s := Store{Dir: dir, Owner: fmt.Sprintf("%x", owner)}
	copy(s.Key[:], key)
	return s, nil
}

// SameOwner reports whether two calls came with the same person's key.
func SameOwner(a, b Store) bool {
	return subtle.ConstantTimeCompare(a.Key[:], b.Key[:]) == 1
}

// ------------------------------------------------------------------ words

// Words is one text for a person in the languages the skill speaks.  The
// server picks the person's language; English is the fallback.
type Words struct {
	EN string `json:"en"`
	DE string `json:"de,omitempty"`
}

// W builds Words.
func W(en, de string) *Words { return &Words{EN: en, DE: de} }

// Time formats a time the way every result of this skill does.
func Time(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// ---------------------------------------------------------------- connect

// ConnectTool is the tool the server calls for the connect step.  It is
// declared under "connect" in the manifest and is not one of the tools.
const ConnectTool = "link_account"

// Actions of a ConnectCall.
const (
	ActionStart      = "start"
	ActionSubmit     = "submit"
	ActionPoll       = "poll"
	ActionRefresh    = "refresh"
	ActionCancel     = "cancel"
	ActionDisconnect = "disconnect"
)

// ConnectCall is what the server sends to the connect tool.
type ConnectCall struct {
	Action string
	// Attempt names one attempt to connect ("session" on the wire); empty
	// for disconnect.
	Attempt string
	// Values are the fields the person filled in; submit only.
	Values map[string]string
}

// ReadConnectCall reads the arguments of the connect tool.
func ReadConnectCall(args map[string]any) ConnectCall {
	c := ConnectCall{Values: map[string]string{}}
	c.Action, _ = args["action"].(string)
	c.Attempt, _ = args["session"].(string)
	if values, ok := args["values"].(map[string]any); ok {
		for name, v := range values {
			if text, ok := v.(string); ok {
				c.Values[name] = text
			}
		}
	}
	return c
}

// States of a Step.
const (
	StateInput  = "input"  // the person fills in Fields
	StateShow   = "show"   // Code is shown; the server polls
	StateDone   = "done"   // connected as Account
	StateFailed = "failed" // Reason says why
)

// Field is one thing the person types in an input step.
type Field struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Label    *Words `json:"label"`
	Hint     *Words `json:"hint,omitempty"`
	Required bool   `json:"required"`
}

// Step is what the connect tool answers.
type Step struct {
	State  string  `json:"state"`
	Title  *Words  `json:"title,omitempty"`
	Text   *Words  `json:"text,omitempty"`
	Fields []Field `json:"fields,omitempty"`
	// Code is the pairing code to show: the 8 characters to type, "ABCDEFGH".
	Code string `json:"code,omitempty"`
	// ExpiresAt is when the code stops working.
	ExpiresAt  string `json:"expires_at,omitempty"`
	CanRefresh bool   `json:"can_refresh,omitempty"`
	// PollAfterS asks to be polled again after this many seconds.
	PollAfterS int `json:"poll_after_s,omitempty"`
	// Account is the linked number, once connected.
	Account string `json:"account,omitempty"`
	// Reason says, for a person, why a step failed.
	Reason *Words `json:"reason,omitempty"`
	// ReasonCode is the skill's stable word for why a step failed, for
	// the server's log: lowercase letters, digits and "_".  The person
	// never sees it.  The words there are are listed in the README.
	ReasonCode string `json:"reason_code,omitempty"`
	// Retry is false where trying again can't help.
	Retry *bool `json:"retry,omitempty"`
}

// Failed is a step that ends the attempt.  code is for the log and the
// tests; the person reads why.
func Failed(code string, why *Words, retry bool) Step {
	return Step{State: StateFailed, ReasonCode: code, Reason: why, Retry: &retry}
}

// ------------------------------------------------------------------- gone

// NeedsConnectingKey is the reserved top-level key of a result or a
// listener chunk that says the link is gone.
const NeedsConnectingKey = "needs_connecting"

// Reasons the server knows.
const (
	GoneLoggedOut  = "logged_out"
	GoneRemoved    = "removed"
	GoneBanned     = "banned"
	GoneTempBanned = "temporarily_banned"
	GoneOther      = "other"
)

// Gone says the person has to link the skill again.  It is an error inside
// the skill and a successful result on the wire.
type Gone struct {
	Reason string
	// Text is the skill's sentence for the person, at most 300 characters.
	Text *Words
	// Until is set when the link comes back by itself at that time: the
	// server then pauses instead of asking the person to link again.
	Until time.Time
}

func (g *Gone) Error() string { return NeedsConnectingKey + ": " + g.Text.EN }

// Result is the answer of a call that found the link gone.
func (g *Gone) Result() map[string]any {
	said := map[string]any{"reason": g.Reason, "text": g.Text}
	if !g.Until.IsZero() {
		said["until"] = Time(g.Until)
	}
	return map[string]any{NeedsConnectingKey: said}
}

// AsGone returns the Gone an error carries, if it does.
func AsGone(err error) (*Gone, bool) {
	var g *Gone
	ok := errors.As(err, &g)
	return g, ok
}

// --------------------------------------------------------------- failures

// Failure is a failed call the person or the model can act on: a stable
// code and one sentence.  It travels as "code: sentence" in
// InvokeResponse.error, as it does in the other skills.
type Failure struct {
	Code    string
	Message string
}

func (f *Failure) Error() string { return f.Code + ": " + f.Message }

// Fail builds a Failure.
func Fail(code, format string, args ...any) *Failure {
	return &Failure{Code: code, Message: fmt.Sprintf(format, args...)}
}

// ErrorText is what goes into InvokeResponse.error for any error.  What is
// not a Failure is not shown: its text may hold what a server said.
func ErrorText(tool string, err error) string {
	var f *Failure
	if errors.As(err, &f) {
		return f.Error()
	}
	return tool + "_failed: The requested operation could not be completed."
}

// -------------------------------------------------------------- recipient

const (
	// DraftArgument is the argument of a send tool the person may edit.
	DraftArgument = "text"
	// AnswersArgument holds the message a draft answers; it is shown above
	// the draft and the tool ignores it.
	AnswersArgument = "answers"
	// RecipientArgument is the argument of a send tool that names who gets
	// the message.
	RecipientArgument = "chat_id"
	// RecipientNameArgument holds the name the person knows the chat by;
	// the server shows it with the question and the tool ignores it.
	RecipientNameArgument = "chat_name"
	// DeleteArgument is the argument of delete_sent_message that names the
	// message; the manifest declares it as that tool's recipient key.
	DeleteArgument = "message"
	// FileArgument is the argument of a file tool that names the file.  The
	// name is the server's: it hands over the files listed under it (see
	// "A file from the conversation" above).
	FileArgument = "attachments"
	// RecipientKey is the reserved top-level key of a send result.
	RecipientKey = "recipient"
)

// NeverPatterns are the chat ids "just do it" is never offered for, as the
// direct send tool declares them: everything that is not a direct chat.
var NeverPatterns = []string{"*@g.us", "*@broadcast", "*@newsletter", "*@bot"}

// Recipient is what a send result says about who was reached.
type Recipient struct {
	// Name is what the person calls them; it replaces what the model
	// passed with the call.
	Name string `json:"name"`
	// Never is true where "just do it" must never be offered or used.
	Never bool `json:"never"`
}

// RecipientOf builds the Recipient of a chat.  Only a direct chat can ever
// earn "just do it".
func RecipientOf(chatID, name, kind string) Recipient {
	direct := kind == "direct" && (strings.HasSuffix(chatID, "@s.whatsapp.net") || strings.HasSuffix(chatID, "@lid"))
	return Recipient{Name: name, Never: !direct}
}
