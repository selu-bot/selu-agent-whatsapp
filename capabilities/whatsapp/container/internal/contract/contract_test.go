package contract

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestStoreAccess(t *testing.T) {
	t.Setenv(StoreDirEnv, "")
	t.Setenv(StoreKeyName, "")
	a, err := StoreAccess(map[string]any{StoreKeyName: "0123456789abcdef-person-a"})
	if err != nil || a.Dir != DefaultStoreDir {
		t.Fatalf("%+v %v", a, err)
	}
	again, _ := StoreAccess(map[string]any{StoreKeyName: "0123456789abcdef-person-a"})
	b, _ := StoreAccess(map[string]any{StoreKeyName: "0123456789abcdef-person-b"})
	if a.Key != again.Key || !SameOwner(a, again) {
		t.Error("the same text gives different keys")
	}
	if a.Key == b.Key || SameOwner(a, b) || a.Owner == b.Owner {
		t.Error("two people share a key")
	}
	if strings.Contains(fmt.Sprintf("%x", a.Key), "30313233") || a.Key == [32]byte{} {
		t.Error("the handed-in text is used as the key itself")
	}
	for _, bad := range []map[string]any{{}, {StoreKeyName: ""}, {StoreKeyName: "short"}, {StoreKeyName: 12345}} {
		if _, err := StoreAccess(bad); !errors.Is(err, ErrNoStoreKey) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	t.Setenv(StoreDirEnv, "/somewhere")
	t.Setenv(StoreKeyName, "from-the-environment-0123456789")
	c, err := StoreAccess(nil)
	if err != nil || c.Dir != "/somewhere" {
		t.Errorf("from the environment: %+v %v", c, err)
	}
}

func TestOnlyADirectChatCanEarnJustDoIt(t *testing.T) {
	for id, kind := range map[string]string{
		"491701111111@s.whatsapp.net": "direct",
		"123456789012345@lid":         "direct",
	} {
		if r := RecipientFor(id, "Anna", kind); r.NeverAuto {
			t.Errorf("%s: %+v", id, r)
		}
	}
	for id, kind := range map[string]string{
		"120363000000000001@g.us":       "group",
		"status@broadcast":              "status",
		"1234567890@broadcast":          "broadcast",
		"120363111111111111@newsletter": "channel",
		"13135550002@bot":               "other",
		// A group that someone calls direct is still a group.
		"120363000000000002@g.us": "direct",
		"":                        "direct",
	} {
		if r := RecipientFor(id, "x", kind); !r.NeverAuto {
			t.Errorf("%s as %s can be allowed without asking: %+v", id, kind, r)
		}
	}
}

func TestFailures(t *testing.T) {
	err := fmt.Errorf("wrapped: %w", NeedsConnecting("Link WhatsApp again."))
	if !IsNeedsConnecting(err) || ErrorText("list_chats", err) != "needs_connecting: Link WhatsApp again." {
		t.Errorf("%q", ErrorText("list_chats", err))
	}
	if IsNeedsConnecting(Fail("send_limit", "x")) {
		t.Error("an ordinary failure counts as needs connecting")
	}
	// What is not a Failure is never shown: it may quote a server.
	if got := ErrorText("read_chat", errors.New("sql: secret detail")); strings.Contains(got, "secret") || !strings.HasPrefix(got, "read_chat_failed: ") {
		t.Errorf("%q", got)
	}
}
