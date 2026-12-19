// Package contract is the one place where this skill meets the parts of the
// Selu server's skill contract that did not exist when it was built.
//
// The skill needs seven additions to the contract (investigation report,
// section 4, "Additions needed").  They were being built in the server while
// this skill was written, and their shape was not settled.  Everything the
// skill assumes about them is written down and implemented here and nowhere
// else: the rest of the code calls this package and knows nothing of how the
// server hands things over.  To wire the skill to the real contract, go
// through A1 to A7 below, compare each with what the server does, and change
// this file (and the block marked FUTURE CONTRACT in manifest.yaml).
//
// What today's contract already covers is used as it is and is not part of
// this package: tools with risk classes, the listener stream, items, the
// listener cursor, undo returned by a tool, "code: sentence" errors.
//
// # A1 — private encrypted store per person
//
// Assumed: the container gets a directory that belongs to one person and
// this capability, survives the container, and is writable by uid 1000.  Its
// path is in the environment variable SELU_STORE_DIR; without the variable
// it is /store.  The key for it arrives with every call in config_json under
// the name SELU_STORE_KEY, as text of at least 16 characters, the same for
// every call of that person and never the same for two people.  (For a
// local test the key may instead be in the environment variable of the same
// name.)  The skill does not use the text as a key directly: it derives its
// database key from it, so the text's format does not matter.
// Implemented by: StoreAccess.
//
// # A2 — one container per person, shared by chat and listener
//
// Assumed: every call for one person — chat tools, the unattended run's
// tools, and all listener streams — reaches the same running container, and
// no call for another person ever does.  The skill holds one WhatsApp
// connection per process and relies on this.  It checks what it can: a call
// whose store key differs from the one the process opened its store with is
// refused (SameOwner), never served from the other person's store.
// Assumed manifest form: see FUTURE CONTRACT in manifest.yaml.
//
// # A3 — a connect step that can show a pairing code
//
// Assumed: the server drives the step by calling tools of the capability
// and showing what they return.  It calls ConnectStartTool with the form's
// fields as arguments (here: "phone" and "accept_notice"), shows the
// "connect" object of the result, then calls ConnectStatusTool every
// "poll_after_s" seconds until "state" is "connected" or "failed".  The
// "connect" object is ConnectStep.  ConnectEndTool disconnects.  The same
// tools work from chat today, which is how the skill can be linked before
// the connect step exists.
// Implemented by: ConnectStep, ConnectResult.
//
// # A4 — a typed "needs connecting again" result
//
// Assumed: a tool call or a listener stream says "this person has to
// connect the skill again" by failing with an error whose code is
// NeedsConnectingCode, in the "code: sentence" form skills use today
// (InvokeResponse.error, or InvokeChunk.error on a stream).  The server
// then stops calling and shows the sentence instead of counting failures.
// Until the server knows the code it sees an ordinary failed call, which is
// harmless: the skill does not contact WhatsApp again in that state.
// Implemented by: NeedsConnecting.
//
// # A5 — an editable draft in an approval
//
// Assumed: the server lets the person edit one text argument of a tool call
// before allowing it and then calls the tool with the edited value.  Which
// argument is declared in the manifest; for both send tools it is
// DraftArgument.  Nothing the skill checks depends on the text, so an edit
// can't move a message to another chat.
//
// # A6 — "just do it" per recipient
//
// Assumed: the server keeps an allowance per tool and recipient, reads the
// recipient from one argument of the call (RecipientArgument, declared in
// the manifest), and lets a skill mark recipients for which the allowance
// can never be offered or earned.  Two markings are assumed, and the skill
// gives both so that either is enough:
//   - per tool, in the manifest: the group tool is declared as never
//     allowed without asking (and has risk class "destructive", which
//     always asks under today's contract already);
//   - per recipient, at run time: RecipientResolveTool returns a Recipient
//     with NeverAuto set for everything that is not a direct chat, and
//     every send result carries the same object.
//
// A recipient is named by the chat id the read tools return: the phone
// number form ("491701234567@s.whatsapp.net") for a direct chat whenever
// WhatsApp tells the number, else its opaque form ("…@lid").  If a chat
// moves from the opaque to the number form the allowance is lost, never
// carried to someone else.
// Implemented by: Recipient, RecipientFor.
//
// # A7 — a larger listener cap
//
// Nothing in the skill depends on it.  The skill holds three listener
// streams (one per kind) in one container; under today's rule listeners
// that share a container count once.
package contract

import (
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// ---------------------------------------------------------------- A1, A2

const (
	// StoreDirEnv names the environment variable with the store's directory.
	StoreDirEnv = "SELU_STORE_DIR"
	// DefaultStoreDir is where the store is when the variable is not set.
	DefaultStoreDir = "/store"
	// StoreKeyName is the name of the key in config_json (and, for local
	// tests, in the environment).
	StoreKeyName = "SELU_STORE_KEY"

	minKeyTextLen = 16
	keyInfo       = "selu-agent-whatsapp store key v1"
	ownerInfo     = "selu-agent-whatsapp store owner v1"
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
// config_json.
func StoreAccess(config map[string]any) (Store, error) {
	dir := os.Getenv(StoreDirEnv)
	if dir == "" {
		dir = DefaultStoreDir
	}
	text, _ := config[StoreKeyName].(string)
	if text == "" {
		text = os.Getenv(StoreKeyName)
	}
	if len(text) < minKeyTextLen {
		return Store{}, ErrNoStoreKey
	}
	key, err := hkdf.Key(sha256.New, []byte(text), nil, keyInfo, 32)
	if err != nil {
		return Store{}, err
	}
	owner, err := hkdf.Key(sha256.New, []byte(text), nil, ownerInfo, 8)
	if err != nil {
		return Store{}, err
	}
	s := Store{Dir: dir, Owner: hex.EncodeToString(owner)}
	copy(s.Key[:], key)
	return s, nil
}

// SameOwner reports whether two calls came with the same person's key.
func SameOwner(a, b Store) bool {
	return subtle.ConstantTimeCompare(a.Key[:], b.Key[:]) == 1
}

// -------------------------------------------------------------------- A3

// The tools the connect step calls.
const (
	ConnectStartTool  = "link_start"
	ConnectStatusTool = "link_status"
	ConnectEndTool    = "unlink"
)

// States of a ConnectStep.
const (
	StateNotConnected = "not_connected" // nothing started
	StateShowCode     = "show_code"     // show Code, the person types it on the phone
	StateConnected    = "connected"
	StateFailed       = "failed" // Reason says why; starting again is possible
)

// ConnectStep is what the connect step shows.
type ConnectStep struct {
	State string `json:"state"`
	// Code is the pairing code to show, "ABCD-EFGH".
	Code string `json:"code,omitempty"`
	// ExpiresAt is when the code stops working.
	ExpiresAt string `json:"expires_at,omitempty"`
	// Reason is a stable word for why a step failed or what is missing.
	Reason string `json:"reason,omitempty"`
	// Message is a sentence for the person, in English.
	Message string `json:"message,omitempty"`
	// Account is the linked number, once connected.
	Account string `json:"account,omitempty"`
	// DeviceName is the name shown under "Linked devices" on the phone.
	DeviceName string `json:"device_name,omitempty"`
	// PollAfterS asks to be asked again after this many seconds.
	PollAfterS int `json:"poll_after_s,omitempty"`
}

// ConnectResult wraps a step the way a connect tool returns it.
func ConnectResult(step ConnectStep) map[string]any {
	return map[string]any{"connect": step}
}

// Time formats a time the way every result of this skill does.
func Time(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// -------------------------------------------------------------------- A4

// NeedsConnectingCode is the code of the typed result.
const NeedsConnectingCode = "needs_connecting"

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

// NeedsConnecting is the result that tells the server the person has to
// connect the skill again.
func NeedsConnecting(sentence string) *Failure {
	return &Failure{Code: NeedsConnectingCode, Message: sentence}
}

// IsNeedsConnecting reports whether an error is that result.
func IsNeedsConnecting(err error) bool {
	var f *Failure
	return errors.As(err, &f) && f.Code == NeedsConnectingCode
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

// ---------------------------------------------------------------- A5, A6

const (
	// DraftArgument is the argument of a send tool the person may edit.
	DraftArgument = "text"
	// RecipientArgument is the argument of a send tool that names who gets
	// the message.
	RecipientArgument = "chat_id"
	// RecipientResolveTool returns the Recipient for a chat id.
	RecipientResolveTool = "describe_chat"
)

// Recipient names who a send tool writes to, for the approval and for the
// per-recipient allowance.
type Recipient struct {
	// ID is the value of RecipientArgument.
	ID string `json:"id"`
	// Name is what the person calls them.
	Name string `json:"name"`
	// Kind is "direct" or "group".
	Kind string `json:"kind"`
	// NeverAuto is true where "just do it" must never be offered or earned.
	NeverAuto bool `json:"never_auto"`
}

// RecipientFor builds the Recipient of a chat.  Only a direct chat can ever
// earn "just do it".
func RecipientFor(chatID, name, kind string) Recipient {
	return Recipient{
		ID:        chatID,
		Name:      name,
		Kind:      kind,
		NeverAuto: kind != "direct" || !strings.HasSuffix(chatID, "@s.whatsapp.net") && !strings.HasSuffix(chatID, "@lid"),
	}
}
