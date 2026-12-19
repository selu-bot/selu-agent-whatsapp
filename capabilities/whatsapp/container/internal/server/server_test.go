package server

import (
	"context"
	"encoding/json"
	"net"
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
	"selu-agent-whatsapp/internal/store"
)

const (
	keyA = "key-of-person-a-0123456789abcdef"
	keyB = "key-of-person-b-0123456789abcdef"
	anna = "491701111111@s.whatsapp.net"
)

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
	t.Setenv(contract.StoreDirEnv, dir)
	t.Setenv(contract.StoreKeyName, "")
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
	cfg := map[string]any{}
	if key != "" {
		cfg[contract.StoreKeyName] = key
	}
	c, _ := json.Marshal(cfg)
	resp, err := r.client.Invoke(context.Background(), &pb.InvokeRequest{ToolName: tool, ArgsJson: a, ConfigJson: c, CapabilityId: "whatsapp"})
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

func TestStoreKeyComesWithTheCall(t *testing.T) {
	r := newRig(t)
	// No key: the skill says what is missing and touches nothing.
	for _, tool := range Tools {
		if tool == "about" {
			continue
		}
		if _, errText := r.invoke(tool, nil, ""); codeOf(errText) != "store_unavailable" {
			t.Errorf("%s without a store key: %q", tool, errText)
		}
	}
	if r.fake.Stats().Connects != 0 {
		t.Fatal("WhatsApp was contacted without a store")
	}

	r.fake.Set(func(f *linktest.Fake) { f.IsLinked = false })
	out, errText := r.invoke("link_status", nil, keyA)
	if errText != "" || out["connect"].(map[string]any)["state"] != contract.StateNotConnected {
		t.Fatalf("link_status with a key: %v %q", out, errText)
	}
	// Another person's key never reaches this person's store.
	if _, errText := r.invoke("link_status", nil, keyB); codeOf(errText) != "other_owner" {
		t.Fatalf("another person's key: %q", errText)
	}
	if _, errText := r.invoke("list_chats", nil, keyB); codeOf(errText) != "other_owner" {
		t.Fatalf("another person's key: %q", errText)
	}
	// The first person is still served.
	if _, errText := r.invoke("link_status", nil, keyA); errText != "" {
		t.Fatalf("the owner after a foreign call: %q", errText)
	}

	// After a restart, the wrong key does not open the store.
	r.srv.Close()
	r2 := &rig{t: t, fake: linktest.New()}
	r2.srv = New(config.Default(), func(context.Context, *store.Store, config.Config) (link.Link, error) { return r2.fake, nil })
	defer r2.srv.Close()
	resp, _ := r2.srv.Invoke(context.Background(), &pb.InvokeRequest{ToolName: "link_status",
		ConfigJson: []byte(`{"SELU_STORE_KEY":"` + keyB + `"}`)})
	if codeOf(resp.Error) != "store_key_rejected" {
		t.Fatalf("wrong key after a restart: %q", resp.Error)
	}
	resp, _ = r2.srv.Invoke(context.Background(), &pb.InvokeRequest{ToolName: "link_status",
		ConfigJson: []byte(`{"SELU_STORE_KEY":"` + keyA + `"}`)})
	if resp.Error != "" {
		t.Fatalf("right key after a restart: %q", resp.Error)
	}
}

func TestToolErrorsAreCodeAndSentence(t *testing.T) {
	r := newRig(t)
	r.fake.Set(func(f *linktest.Fake) { f.IsLinked = false })
	cases := map[string]string{
		"list_chats":         contract.NeedsConnectingCode,
		"read_chat":          contract.NeedsConnectingCode,
		"send_message":       contract.NeedsConnectingCode,
		"send_group_message": contract.NeedsConnectingCode,
		"watch_messages":     contract.NeedsConnectingCode,
		"forward_message":    "unknown_tool",
		"post_status":        "unknown_tool",
		"join_group":         "unknown_tool",
		"mark_read":          "unknown_tool",
	}
	for tool, want := range cases {
		_, errText := r.invoke(tool, map[string]any{"chat_id": anna, "text": "hi"}, keyA)
		if codeOf(errText) != want {
			t.Errorf("%s: %q, want %s", tool, errText, want)
		}
	}
	resp, err := r.client.Invoke(context.Background(), &pb.InvokeRequest{ToolName: "list_chats", ArgsJson: []byte("[1,2")})
	if err != nil || codeOf(resp.Error) != "invalid_arguments" {
		t.Errorf("broken arguments: %v %v", resp, err)
	}
}

func TestListenerOverTheWire(t *testing.T) {
	r := newRig(t)
	cfg, _ := json.Marshal(map[string]any{contract.StoreKeyName: keyA})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream, err := r.client.StreamInvoke(ctx, &pb.InvokeRequest{ToolName: "watch_messages", ArgsJson: []byte(`{"kind":"message"}`), ConfigJson: cfg})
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

	// Logged out on the phone: the stream ends with the typed result.
	r.fake.Set(func(f *linktest.Fake) { f.IsLinked, f.IsConnected = false, false })
	r.fake.Emit(link.EvStopped{Reason: link.LoggedOut})
	last, err := stream.Recv()
	if err != nil {
		t.Fatalf("the stream broke instead of ending with an error chunk: %v", err)
	}
	if codeOf(last.Error) != contract.NeedsConnectingCode || !last.Done || !strings.Contains(last.Error, "Link WhatsApp again") {
		t.Fatalf("last chunk: %+v", last)
	}

	// A new attempt is answered at once, the same way.
	stream, err = r.client.StreamInvoke(ctx, &pb.InvokeRequest{ToolName: "watch_messages", ConfigJson: cfg})
	if err != nil {
		t.Fatal(err)
	}
	again, err := stream.Recv()
	if err != nil || codeOf(again.Error) != contract.NeedsConnectingCode {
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
	cfg, _ := json.Marshal(map[string]any{contract.StoreKeyName: keyA})
	stream, err := r.client.StreamInvoke(context.Background(), &pb.InvokeRequest{ToolName: "watch_messages", ConfigJson: cfg})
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
