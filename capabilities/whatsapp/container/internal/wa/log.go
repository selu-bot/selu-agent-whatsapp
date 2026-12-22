package wa

import (
	"sync/atomic"

	waBinary "go.mau.fi/whatsmeow/binary"
	waLog "go.mau.fi/whatsmeow/util/log"

	"selu-agent-whatsapp/internal/link"
)

// The library's own log, as far as it may be written.
//
// Warnings and errors are written as the library gives them.  At info
// level the library also prints the linked account's number ("Successfully
// paired …", "Updated LID to …") and whole protocol nodes ("Got prekey
// count from server: …"), so info is not simply switched on: only the
// lines listed in infoLines are written, each of which says what happened
// to the connection and carries at most a code of WhatsApp's.  Debug is
// never written.
//
// What a login connection receives is looked at, not written: the library
// hands every node it receives to its "Recv" debug log before handling it,
// and that is the only place where the arrival of the code the person
// typed on the phone can be seen (the library handles it without telling
// anyone).  loginWatch reads the kind of node from it and nothing else.

// infoLines are the library's info lines that are written, by their
// format.  A format that is not here is dropped; "Successfully paired %s"
// is written without the number.
var infoLines = map[string]bool{
	"Got 515 code, but login autoreconnect is disabled, not reconnecting":           true,
	"Got 515 code, reconnecting...":                                                 true,
	"Got device removed stream error, sending LoggedOut event and deleting session": true,
	"Got replaced stream error, sending StreamReplaced event":                       true,
	"Got %s stream error, refreshing CAT before reconnecting...":                    true,
	"Got %s connect failure, sending LoggedOut event and deleting session":          true,
	"Got %d/%s connect failure, refreshing CAT before reconnecting...":              true,
	"Successfully authenticated":                                                    true,
	"Uploading %d new prekeys to server":                                            true,
	"Migrated %d sessions, %d identity keys and %d sender keys from %s to %s":       false, // names both ids of the account
	"Updated LID to %s":                                           false,
	"Got prekey count from server: %s":                            false,
	"Sending key request for app state keys %+v":                  false,
	"Stored %d message secret keys from history sync":             true,
	"Stored %d privacy tokens from history sync":                  true,
	"Updating contact store with %d push names from history sync": true,
	"Ignoring app state recovery response for %s as current version %d is newer than or equal to recovery version %d": false,
}

const pairedLine = "Successfully paired %s"

// loginWatch is what the log tells the link about a login connection.
type loginWatch struct {
	// on is true while the connection is a login connection: no account
	// is linked on it, so nothing a person wrote can arrive.
	on atomic.Bool
	// seen gets link.EvPairCodeEntered and link.EvLoginSignal.
	seen func(any)
}

// received looks at one node a login connection received.  It reads the
// node's kind and WhatsApp's code for it; no content, no id of anyone.
func (w *loginWatch) received(node *waBinary.Node) {
	if node == nil || w.seen == nil || !w.on.Load() {
		return
	}
	ev, ok := loginEvent(node)
	if ok {
		w.seen(ev)
	}
}

// loginEvent says what a node on a login connection means for linking, if
// anything.
func loginEvent(node *waBinary.Node) (any, bool) {
	switch node.Tag {
	case "notification":
		reg, ok := node.GetOptionalChildByTag("link_code_companion_reg")
		if !ok {
			return nil, false
		}
		stage, _ := reg.Attrs["stage"].(string)
		if stage == "refresh_code" {
			return nil, false // the library reports this one itself
		}
		if stage == "" {
			stage = "unnamed"
		}
		return link.EvPairCodeEntered{Stage: stage}, true
	case "stream:error":
		code, _ := node.Attrs["code"].(string)
		if code == "" {
			if children := node.GetChildren(); len(children) > 0 {
				code = children[0].Tag
			}
		}
		return link.EvLoginSignal{Kind: "stream_error", Code: code}, true
	case "failure":
		code, _ := node.Attrs["reason"].(string)
		return link.EvLoginSignal{Kind: "failure", Code: code}, true
	case "xmlstreamend":
		return link.EvLoginSignal{Kind: "stream_end"}, true
	}
	return nil, false
}

// filteredLog is the waLog.Logger the library gets.
type filteredLog struct {
	out   waLog.Logger
	recv  bool
	watch *loginWatch
}

func newLog(watch *loginWatch) waLog.Logger {
	return &filteredLog{out: waLog.Stdout("whatsmeow", "INFO", false), watch: watch}
}

func (f *filteredLog) Warnf(msg string, args ...any)  { f.out.Warnf(msg, args...) }
func (f *filteredLog) Errorf(msg string, args ...any) { f.out.Errorf(msg, args...) }

func (f *filteredLog) Infof(msg string, args ...any) {
	switch {
	case msg == pairedLine:
		f.out.Infof("Successfully paired")
	case infoLines[msg]:
		f.out.Infof(msg, args...)
	}
}

func (f *filteredLog) Debugf(_ string, args ...any) {
	if !f.recv || len(args) != 1 {
		return
	}
	if node, ok := args[0].(*waBinary.Node); ok {
		f.watch.received(node)
	}
}

func (f *filteredLog) Sub(module string) waLog.Logger {
	return &filteredLog{out: f.out.Sub(module), recv: module == "Recv", watch: f.watch}
}
