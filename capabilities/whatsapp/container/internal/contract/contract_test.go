package contract

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func storeContext(key []byte, path string) []byte {
	store := map[string]any{"key": base64.StdEncoding.EncodeToString(key)}
	if path != "" {
		store["path"] = path
	}
	raw, _ := json.Marshal(map[string]any{"store": store, "something_later": map[string]any{"x": 1}})
	return raw
}

func TestStoreAccess(t *testing.T) {
	t.Setenv(StorePathEnv, "")
	keyA, keyB := bytes.Repeat([]byte{0xA1}, 32), bytes.Repeat([]byte{0xB2}, 32)
	a, err := StoreAccess(storeContext(keyA, ""))
	if err != nil || a.Dir != DefaultStorePath {
		t.Fatalf("%+v %v", a, err)
	}
	again, _ := StoreAccess(storeContext(keyA, "/store"))
	b, _ := StoreAccess(storeContext(keyB, ""))
	if a.Key != again.Key || !SameOwner(a, again) {
		t.Error("the same key gives different keys")
	}
	if a.Key == b.Key || SameOwner(a, b) || a.Owner == b.Owner {
		t.Error("two people share a key")
	}
	if bytes.Equal(a.Key[:], keyA) || a.Key == [32]byte{} {
		t.Error("the handed-in key is used as the database key itself")
	}
	// The path the server names is used; the environment only says where
	// when the call does not.
	t.Setenv(StorePathEnv, "/somewhere")
	if c, _ := StoreAccess(storeContext(keyA, "")); c.Dir != "/somewhere" {
		t.Errorf("path from the environment: %+v", c)
	}
	if c, _ := StoreAccess(storeContext(keyA, "/elsewhere")); c.Dir != "/elsewhere" {
		t.Errorf("path from the call: %+v", c)
	}
	// No key, no store: a call the server makes for nobody carries none,
	// and the key is never taken from the environment or from config_json.
	t.Setenv("SELU_STORE_KEY", base64.StdEncoding.EncodeToString(keyA))
	for _, bad := range []string{
		``, `{}`, `null`, `[1`, `{"store":{}}`, `{"store":{"key":""}}`,
		`{"store":{"key":"short"}}`, `{"store":{"key":12345}}`,
		`{"store":{"key":"` + base64.StdEncoding.EncodeToString(keyA[:16]) + `"}}`,
		`{"SELU_STORE_KEY":"` + base64.StdEncoding.EncodeToString(keyA) + `"}`,
	} {
		if _, err := StoreAccess([]byte(bad)); !errors.Is(err, ErrNoStoreKey) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestOnlyADirectChatCanEarnJustDoIt(t *testing.T) {
	for id, kind := range map[string]string{
		"491701111111@s.whatsapp.net": "direct",
		"123456789012345@lid":         "direct",
	} {
		if r := RecipientOf(id, "Anna", kind); r.Never || r.Name != "Anna" {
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
		if r := RecipientOf(id, "x", kind); !r.Never {
			t.Errorf("%s as %s can be allowed without asking: %+v", id, kind, r)
		}
	}
}

func TestTheLinkIsGoneIsAResultNotAnError(t *testing.T) {
	gone := &Gone{Reason: GoneRemoved, Text: W("Link WhatsApp again.", "Verbinde WhatsApp neu.")}
	g, ok := AsGone(fmt.Errorf("wrapped: %w", gone))
	if !ok || g != gone {
		t.Fatal("a wrapped Gone is not found")
	}
	if _, ok := AsGone(Fail("send_limit", "x")); ok {
		t.Error("an ordinary failure counts as needs connecting")
	}
	raw, _ := json.Marshal(gone.Result())
	if string(raw) != `{"needs_connecting":{"reason":"removed","text":{"en":"Link WhatsApp again.","de":"Verbinde WhatsApp neu."}}}` {
		t.Errorf("%s", raw)
	}
	gone.Until = time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	raw, _ = json.Marshal(gone.Result())
	if !strings.Contains(string(raw), `"until":"2026-12-20T08:00:00Z"`) {
		t.Errorf("%s", raw)
	}
}

func TestConnectCall(t *testing.T) {
	var args map[string]any
	json.Unmarshal([]byte(`{"action":"submit","session":"abc","language":"de","values":{"phone":"+49 170 1234567","other":7}}`), &args)
	c := ReadConnectCall(args)
	if c.Action != ActionSubmit || c.Attempt != "abc" || c.Values["phone"] != "+49 170 1234567" || len(c.Values) != 1 {
		t.Errorf("%+v", c)
	}
	if c := ReadConnectCall(map[string]any{}); c.Action != "" || c.Values == nil {
		t.Errorf("%+v", c)
	}
	// A step travels the way the server reads it.
	raw, _ := json.Marshal(Failed("too_many_codes", W("No.", "Nein."), false))
	if string(raw) != `{"state":"failed","reason":{"en":"No.","de":"Nein."},"reason_code":"too_many_codes","retry":false}` {
		t.Errorf("%s", raw)
	}
	// A field that may stay empty says so: the server takes a field
	// without "required" as required.
	raw, _ = json.Marshal(Field{Name: "correction", Type: "phone", Label: W("a", "b")})
	if !strings.Contains(string(raw), `"required":false`) {
		t.Errorf("%s", raw)
	}
}

func TestFailures(t *testing.T) {
	if got := ErrorText("list_chats", Fail("send_limit", "Too many.")); got != "send_limit: Too many." {
		t.Errorf("%q", got)
	}
	// What is not a Failure is never shown: it may quote a server.
	if got := ErrorText("read_chat", errors.New("sql: secret detail")); strings.Contains(got, "secret") || !strings.HasPrefix(got, "read_chat_failed: ") {
		t.Errorf("%q", got)
	}
}
