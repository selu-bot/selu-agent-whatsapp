package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"selu-agent-whatsapp/internal/config"
	"selu-agent-whatsapp/internal/contract"
	"selu-agent-whatsapp/internal/link"
	"selu-agent-whatsapp/internal/link/linktest"
	"selu-agent-whatsapp/internal/pb"
	"selu-agent-whatsapp/internal/session"
	"selu-agent-whatsapp/internal/store"
)

const (
	keyA = "key-of-person-a-0123456789abcdef" // 32 bytes each
	keyB = "key-of-person-b-0123456789abcdef"
	anna = "491701111111@s.whatsapp.net"
)

// storeContext is the context_json the server sends with a call for a
// person: where their store is and its key.
func storeContext(dir, key string) []byte {
	if key == "" {
		return nil
	}
	raw, _ := json.Marshal(map[string]any{"store": map[string]any{"path": dir, "key": base64.StdEncoding.EncodeToString([]byte(key))}})
	return raw
}

type rig struct {
	t      *testing.T
	srv    *Server
	fake   *linktest.Fake
	client pb.CapabilityClient
	dir    string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.CoalesceQuiet = 0 // report at the next tick
	cfg.ConnectWait = 200 * time.Millisecond
	r := &rig{t: t, fake: linktest.New(), dir: dir}
	r.srv = New(cfg, func(context.Context, *store.Store, config.Config) (link.Link, error) { return r.fake, nil })

	lis := bufconn.Listen(1 << 20)
	g := grpc.NewServer()
	pb.RegisterCapabilityServer(g, r.srv)
	go g.Serve(lis)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	r.client = pb.NewCapabilityClient(conn)
	t.Cleanup(func() { conn.Close(); r.srv.Close(); g.Stop() })
	return r
}

func (r *rig) invoke(tool string, args map[string]any, key string) (map[string]any, string) {
	r.t.Helper()
	a, _ := json.Marshal(args)
	resp, err := r.client.Invoke(context.Background(), &pb.InvokeRequest{ToolName: tool, ArgsJson: a, ContextJson: storeContext(r.dir, key), CapabilityId: "whatsapp"})
	if err != nil {
		r.t.Fatalf("%s: gRPC status %v; a failure belongs into InvokeResponse.error", tool, err)
	}
	var out map[string]any
	if len(resp.ResultJson) > 0 {
		if err := json.Unmarshal(resp.ResultJson, &out); err != nil {
			r.t.Fatalf("%s: result is not a JSON object: %s", tool, resp.ResultJson)
		}
		if _, has := out["error"]; has {
			r.t.Errorf("%s: a result must not have a key named error", tool)
		}
	}
	return out, resp.Error
}

func codeOf(errText string) string {
	code, _, _ := strings.Cut(errText, ":")
	return code
}

func TestHealthcheckAndAboutNeedNothing(t *testing.T) {
	r := newRig(t)
	h, err := r.client.Healthcheck(context.Background(), &pb.HealthRequest{})
	if err != nil || !h.Ready {
		t.Fatalf("healthcheck: %v %v", h, err)
	}
	out, errText := r.invoke("about", nil, "")
	if errText != "" {
		t.Fatal(errText)
	}
	notice := out["notice"].(string)
	for _, must := range []string{"not an official", "terms", "ban", "encryption key", "Chrome (Linux)"} {
		if !strings.Contains(notice, must) {
			t.Errorf("the notice does not mention %q", must)
		}
	}
	if out["device_name"] != "Chrome (Linux)" || len(out["never"].([]any)) < 6 {
		t.Errorf("about: %v", out)
	}
}

// gone returns what a result says under the reserved key, if it does.
func gone(out map[string]any) map[string]any {
	said, _ := out[contract.NeedsConnectingKey].(map[string]any)
	return said
}

func TestStoreKeyComesWithTheCall(t *testing.T) {
	r := newRig(t)
	// Nothing is opened when the process starts: the key is not there yet.
	if entries, _ := os.ReadDir(r.dir); len(entries) != 0 {
		t.Fatalf("the store was touched before a call brought its key: %v", entries)
	}
	// A call without a key (the server makes those for nobody): the skill
	// says what is missing and touches nothing.  The key is not looked for
	// in config_json or in the environment.
	t.Setenv("SELU_STORE_KEY", keyA)
	for _, tool := range append([]string{contract.ConnectTool}, Tools...) {
		if tool == "about" {
			continue
		}
		if _, errText := r.invoke(tool, nil, ""); codeOf(errText) != "store_unavailable" {
			t.Errorf("%s without a store key: %q", tool, errText)
		}
	}
	resp, _ := r.srv.Invoke(context.Background(), &pb.InvokeRequest{ToolName: "list_chats",
		ConfigJson: []byte(`{"SELU_STORE_KEY":"` + keyA + `"}`)})
	if codeOf(resp.Error) != "store_unavailable" {
		t.Errorf("a key in config_json was used: %q", resp.Error)
	}
	if entries, _ := os.ReadDir(r.dir); len(entries) != 0 || r.fake.Stats().Connects != 0 {
		t.Fatal("the store or WhatsApp was touched without a key")
	}

	// The first call with a key opens the store.
	r.fake.Set(func(f *linktest.Fake) { f.IsLinked = false })
	out, errText := r.invoke(contract.ConnectTool, map[string]any{"action": "start", "session": "s1", "language": "de"}, keyA)
	if errText != "" || out["state"] != contract.StateInput {
		t.Fatalf("start with a key: %v %q", out, errText)
	}
	raw, err := os.ReadFile(filepath.Join(r.dir, store.FileName))
	if err != nil || len(raw) == 0 || bytes.Contains(raw, []byte("SQLite format 3")) {
		t.Fatalf("the store is not there, or not encrypted: %v", err)
	}
	// Another person's key never reaches this person's store.
	for _, tool := range []string{contract.ConnectTool, "list_chats"} {
		if _, errText := r.invoke(tool, map[string]any{"action": "poll"}, keyB); codeOf(errText) != "other_owner" {
			t.Fatalf("%s with another person's key: %q", tool, errText)
		}
	}
	// The first person is still served.
	if _, errText := r.invoke(contract.ConnectTool, map[string]any{"action": "poll"}, keyA); errText != "" {
		t.Fatalf("the owner after a foreign call: %q", errText)
	}

	// After a restart, the wrong key does not open the store.
	r.srv.Close()
	r2 := &rig{t: t, fake: linktest.New(), dir: r.dir}
	r2.srv = New(config.Default(), func(context.Context, *store.Store, config.Config) (link.Link, error) { return r2.fake, nil })
	defer r2.srv.Close()
	resp, _ = r2.srv.Invoke(context.Background(), &pb.InvokeRequest{ToolName: "list_chats", ContextJson: storeContext(r.dir, keyB)})
	if codeOf(resp.Error) != "store_key_rejected" {
		t.Fatalf("wrong key after a restart: %q", resp.Error)
	}
	resp, _ = r2.srv.Invoke(context.Background(), &pb.InvokeRequest{ToolName: "list_chats", ContextJson: storeContext(r.dir, keyA)})
	if resp.Error != "" {
		t.Fatalf("right key after a restart: %q", resp.Error)
	}
}

func TestConnectStepOverTheWire(t *testing.T) {
	r := newRig(t)
	r.fake.Set(func(f *linktest.Fake) { f.IsLinked = false })
	call := func(action string, values map[string]any) map[string]any {
		t.Helper()
		args := map[string]any{"action": action, "session": "5f0c8a3e-attempt", "language": "de"}
		if values != nil {
			args["values"] = values
		}
		out, errText := r.invoke(contract.ConnectTool, args, keyA)
		if errText != "" {
			t.Fatalf("%s: a step is never an error: %q", action, errText)
		}
		return out
	}
	en := func(v any) string { return v.(map[string]any)["en"].(string) }

	step := call("start", nil)
	field := step["fields"].([]any)[0].(map[string]any)
	if step["state"] != "input" || field["name"] != "phone" || field["type"] != "phone" || field["required"] != true ||
		!strings.Contains(en(step["text"]), "not an official") || step["text"].(map[string]any)["de"] == "" || en(field["label"]) == "" {
		t.Fatalf("start: %v", step)
	}
	// The number comes back in its international form with one field that
	// may stay empty; going on with it empty is the yes.
	step = call("submit", map[string]any{"phone": "+49 0170 1234567"})
	field = step["fields"].([]any)[0].(map[string]any)
	if step["state"] != "input" || field["name"] != "correction" || field["type"] != "phone" || field["required"] != false ||
		!strings.Contains(en(step["text"]), "+49 170 1234567") || !strings.Contains(en(step["title"]), "+49 170 1234567") {
		t.Fatalf("number shown back: %v", step)
	}
	if n := len(r.fake.Stats().PairCalls); n != 0 {
		t.Fatalf("a code was asked for before the yes")
	}
	step = call("submit", map[string]any{})
	if got := r.fake.Stats().PairCalls; len(got) != 1 || !strings.HasPrefix(got[0], "491701234567|") {
		t.Fatalf("code asked with %v", got)
	}
	if step["state"] != "show" || step["code"] != "AAAABBBB" || step["can_refresh"] != true || step["poll_after_s"] != float64(2) {
		t.Fatalf("submit: %v", step)
	}
	if _, err := time.Parse(time.RFC3339, step["expires_at"].(string)); err != nil {
		t.Fatalf("expires_at: %v", step["expires_at"])
	}
	if again := call("poll", nil); !reflect.DeepEqual(again, step) {
		t.Fatalf("poll changed the step: %v", again)
	}
	r.fake.Set(func(f *linktest.Fake) { f.IsLinked = true })
	r.fake.Emit(link.EvPaired{Account: "+491700000000"})
	if step = call("poll", nil); step["state"] != "done" || step["account"] != "+491700000000" {
		t.Fatalf("after pairing: %v", step)
	}
	// The pairing log is kept in the person's volume, beside the store,
	// where it outlives this container.
	if kept, err := os.ReadFile(filepath.Join(r.dir, session.TrailName)); err != nil ||
		!strings.Contains(string(kept), "event=code_issued") || !strings.Contains(string(kept), "event=pairing_completed") || strings.Contains(string(kept), "1701234567") {
		t.Fatalf("the kept pairing log: %v\n%s", err, kept)
	}
	// A failed step says why to the person and, as a code, to the server's
	// log.
	if step = call("cancel", nil); step["state"] != "failed" || step["reason_code"] != "cancelled" || en(step["reason"]) == "" {
		t.Fatalf("cancel: %v", step)
	}
	// Disconnect: the device is removed at WhatsApp, and every tool then
	// says the link is gone.
	call("disconnect", nil)
	if r.fake.Stats().Unlinks != 1 {
		t.Fatal("disconnect did not unlink the device")
	}
	out, errText := r.invoke("list_chats", nil, keyA)
	if errText != "" || gone(out) == nil {
		t.Fatalf("after disconnect: %v %q", out, errText)
	}
}

func TestTheLinkIsGoneIsASuccessfulResult(t *testing.T) {
	r := newRig(t)
	r.fake.Set(func(f *linktest.Fake) { f.IsLinked = false })
	for _, tool := range []string{"list_chats", "read_chat", "find_chat", "describe_chat", "get_message", "send_message", "send_group_message", "delete_sent_message", "watch_messages"} {
		out, errText := r.invoke(tool, map[string]any{"chat_id": anna, "text": "hi", "query": "a", "message": anna + "/X"}, keyA)
		said := gone(out)
		if errText != "" || said == nil || len(out) != 1 {
			t.Errorf("%s: %v %q", tool, out, errText)
			continue
		}
		text, _ := said["text"].(map[string]any)
		if said["reason"] != "other" || text["en"] == "" || text["de"] == "" {
			t.Errorf("%s: %v", tool, said)
		}
	}
	// No other result uses one of the server's keys.
	r2 := newRig(t)
	out, errText := r2.invoke("list_chats", nil, keyA)
	if errText != "" {
		t.Fatal(errText)
	}
	for _, reserved := range []string{contract.NeedsConnectingKey, contract.RecipientKey, "changed_by_the_user"} {
		if _, has := out[reserved]; has {
			t.Errorf("list_chats uses the reserved key %s", reserved)
		}
	}
}

func TestToolErrorsAreCodeAndSentence(t *testing.T) {
	r := newRig(t)
	// The tools the first version had for linking are gone: the server
	// leads the person through it, the model never does.
	for _, tool := range []string{"forward_message", "post_status", "join_group", "mark_read", "link_start", "link_status", "unlink"} {
		_, errText := r.invoke(tool, map[string]any{"chat_id": anna, "text": "hi"}, keyA)
		if codeOf(errText) != "unknown_tool" {
			t.Errorf("%s: %q, want unknown_tool", tool, errText)
		}
	}
	if _, errText := r.invoke("read_chat", map[string]any{"chat_id": "nobody@s.whatsapp.net"}, keyA); codeOf(errText) != "unknown_chat" {
		t.Errorf("unknown chat: %q", errText)
	}
	resp, err := r.client.Invoke(context.Background(), &pb.InvokeRequest{ToolName: "list_chats", ArgsJson: []byte("[1,2")})
	if err != nil || codeOf(resp.Error) != "invalid_arguments" {
		t.Errorf("broken arguments: %v %v", resp, err)
	}
}

func TestListenerOverTheWire(t *testing.T) {
	r := newRig(t)
	storeCtx := storeContext(r.dir, keyA)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream, err := r.client.StreamInvoke(ctx, &pb.InvokeRequest{ToolName: "watch_messages", ArgsJson: []byte(`{"kind":"message"}`), ContextJson: storeCtx})
	if err != nil {
		t.Fatal(err)
	}
	first, err := stream.Recv()
	if err != nil || first.Error != "" || first.Done {
		t.Fatalf("first chunk: %v %v", first, err)
	}
	var chunk struct {
		Items  []map[string]any `json:"items"`
		Cursor string           `json:"cursor"`
	}
	if err := json.Unmarshal(first.Data, &chunk); err != nil || chunk.Items == nil || len(chunk.Items) != 0 || chunk.Cursor == "" {
		t.Fatalf("first chunk is %s", first.Data)
	}

	r.fake.Set(func(f *linktest.Fake) { f.AddressBook[anna] = "Anna" })
	r.fake.Emit(link.EvMessage{Message: link.Message{ID: "M1", Chat: anna, Kind: link.Direct, Sender: anna, Time: time.Now(), Text: "Kommst du?"}})
	second, err := stream.Recv()
	if err != nil || second.Error != "" {
		t.Fatalf("second chunk: %v %v", second, err)
	}
	if err := json.Unmarshal(second.Data, &chunk); err != nil || len(chunk.Items) != 1 {
		t.Fatalf("second chunk is %s", second.Data)
	}
	it := chunk.Items[0]
	if it["chat_name"] != "Anna" || it["excerpt"] != "Kommst du?" || it["id"] != anna+"/M1" {
		t.Errorf("item: %v", it)
	}

	// The detail tool takes what the item carries.
	full, errText := r.invoke("get_message", map[string]any{"message": it["message"]}, keyA)
	if errText != "" || full["text"] != "Kommst du?" {
		t.Fatalf("get_message: %v %q", full, errText)
	}

	// Logged out on the phone: the last chunk says so under the reserved
	// key, as data and not as an error, and the stream ends.
	isGone := func(c *pb.InvokeChunk) bool {
		var out map[string]any
		json.Unmarshal(c.Data, &out)
		said := gone(out)
		return c.Error == "" && c.Done && said != nil && said["reason"] == "removed" &&
			strings.Contains(said["text"].(map[string]any)["en"].(string), "Link WhatsApp again")
	}
	r.fake.Set(func(f *linktest.Fake) { f.IsLinked, f.IsConnected = false, false })
	r.fake.Emit(link.EvStopped{Reason: link.LoggedOut})
	last, err := stream.Recv()
	if err != nil {
		t.Fatalf("the stream broke instead of ending with a last chunk: %v", err)
	}
	if !isGone(last) {
		t.Fatalf("last chunk: %+v", last)
	}
	if _, err := stream.Recv(); err != io.EOF {
		t.Fatalf("the stream stayed open after its last chunk: %v", err)
	}

	// A new attempt is answered at once, the same way.
	stream, err = r.client.StreamInvoke(ctx, &pb.InvokeRequest{ToolName: "watch_messages", ContextJson: storeCtx})
	if err != nil {
		t.Fatal(err)
	}
	again, err := stream.Recv()
	if err != nil || !isGone(again) {
		t.Fatalf("second attempt: %v %v", again, err)
	}

	// Any other tool called as a stream answers with one chunk.
	stream, _ = r.client.StreamInvoke(ctx, &pb.InvokeRequest{ToolName: "about"})
	one, err := stream.Recv()
	if err != nil || !one.Done || !strings.Contains(string(one.Data), "notice") {
		t.Fatalf("about as a stream: %v %v", one, err)
	}
}

func TestStreamsEndWhenTheServerStops(t *testing.T) {
	r := newRig(t)
	storeCtx := storeContext(r.dir, keyA)
	stream, err := r.client.StreamInvoke(context.Background(), &pb.InvokeRequest{ToolName: "watch_messages", ContextJson: storeCtx})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { stream.Recv(); close(done) }()
	r.srv.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream stayed open after the server stopped")
	}
	if r.fake.Stats().Disconnects == 0 {
		t.Error("the link was not disconnected")
	}
}
