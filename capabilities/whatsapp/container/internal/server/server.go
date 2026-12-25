// Package server is the gRPC face of the capability: Healthcheck, Invoke
// and StreamInvoke, and the table of tools.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"selu-agent-whatsapp/internal/config"
	"selu-agent-whatsapp/internal/contract"
	"selu-agent-whatsapp/internal/link"
	"selu-agent-whatsapp/internal/pb"
	"selu-agent-whatsapp/internal/rules"
	"selu-agent-whatsapp/internal/session"
	"selu-agent-whatsapp/internal/store"
)

// LinkFactory makes the link on an open store.
type LinkFactory func(ctx context.Context, st *store.Store, cfg config.Config) (link.Link, error)

// Server implements the Capability service.
type Server struct {
	pb.UnimplementedCapabilityServer

	cfg     config.Config
	newLink LinkFactory
	now     func() time.Time

	uploads uploads

	mu      sync.Mutex
	owner   contract.Store
	session *session.Session
	st      *store.Store
	cancel  context.CancelFunc
	closing chan struct{}
}

// New returns a Server.
func New(cfg config.Config, newLink LinkFactory) *Server {
	return &Server{cfg: cfg, newLink: newLink, now: time.Now, closing: make(chan struct{}),
		uploads: uploads{max: cfg.MaxFileBytes, now: time.Now}}
}

// Close ends every stream, disconnects the link and closes the store.
func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.closing:
	default:
		close(s.closing)
	}
	if s.session != nil {
		s.cancel()
		s.session.Close()
		s.st.Close()
		s.session = nil
	}
}

// sessionFor returns the one session of this process.  The key of the
// store comes with every call and never at start, so the store is opened
// here, by the first call that brings one.  A call with another person's
// key is refused: this process holds one person's link.
func (s *Server) sessionFor(ctx context.Context, contextJSON []byte) (*session.Session, error) {
	access, err := contract.StoreAccess(contextJSON)
	if err != nil {
		return nil, contract.Fail("store_unavailable",
			"This call came without the key of the private store, so WhatsApp can't be used with it.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session != nil {
		if !contract.SameOwner(s.owner, access) {
			return nil, contract.Fail("other_owner",
				"This container holds another person's WhatsApp link and does not serve this call.")
		}
		return s.session, nil
	}
	st, err := store.Open(access.Dir, access.Key)
	switch {
	case errors.Is(err, store.ErrWrongKey):
		return nil, contract.Fail("store_key_rejected",
			"The store with the keys of the WhatsApp link can't be opened with the key this Selu handed over. Nothing was changed.")
	case err != nil:
		log.Printf("store: %v", err)
		return nil, contract.Fail("store_unavailable",
			"The private store for the keys of the WhatsApp link can't be used.")
	}
	ln, err := s.newLink(ctx, st, s.cfg)
	if err != nil {
		st.Close()
		log.Printf("link: %v", err)
		return nil, contract.Fail("store_unavailable", "The keys of the WhatsApp link could not be loaded.")
	}
	sess, err := session.New(s.cfg, st, ln, s.now)
	if err != nil {
		st.Close()
		log.Printf("session: %v", err)
		return nil, contract.Fail("store_unavailable", "The private store for the WhatsApp link can't be used.")
	}
	// The pairing log outlives the container: it is kept in the volume too.
	sess.KeepTrail(filepath.Join(st.Dir(), session.TrailName))
	runCtx, cancel := context.WithCancel(context.Background())
	go sess.Run(runCtx)
	s.session, s.st, s.owner, s.cancel = sess, st, access, cancel
	return sess, nil
}

// Healthcheck says the server takes calls.
func (s *Server) Healthcheck(context.Context, *pb.HealthRequest) (*pb.HealthResponse, error) {
	return &pb.HealthResponse{Ready: true, Message: "ok"}, nil
}

type args map[string]any

func (a args) text(name string) string {
	v, _ := a[name].(string)
	return v
}

func (a args) number(name string) int {
	switch v := a[name].(type) {
	case float64:
		return int(v)
	case string:
		var n int
		_ = json.Unmarshal([]byte(v), &n)
		return n
	}
	return 0
}

func (a args) flag(name string) bool {
	switch v := a[name].(type) {
	case bool:
		return v
	case string:
		return v == "true" || v == "yes" || v == "1"
	}
	return false
}

func decode(raw []byte) (map[string]any, bool) {
	if len(raw) == 0 {
		return map[string]any{}, true
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, false
	}
	if out == nil { // JSON null
		out = map[string]any{}
	}
	return out, true
}

// Tools is every tool the Selu can call.  The manifest lists the same
// names; a test compares the two.  The connect tool is not among them:
// only the server calls it.
var Tools = []string{
	"about",
	"watch_messages", "get_message", "read_chat", "list_chats", "find_chat", "describe_chat",
	rules.ToolSendDirect, rules.ToolSendGroup, rules.ToolSendFileDirect, rules.ToolSendFileGroup,
	"delete_sent_message",
}

// about answers without a store and without an account: what the skill is
// and what a person must know before linking.
func (s *Server) about() map[string]any {
	return map[string]any{
		"skill":          "whatsapp",
		"route":          "unofficial linked device (whatsmeow)",
		"device_name":    s.cfg.DeviceName,
		"notice":         session.NoticeFor(s.cfg.DeviceName),
		"keeps_days":     int(s.cfg.Window / (24 * time.Hour)),
		"sends_per_hour": s.cfg.SendLimitPerHour,
		"never": []string{
			"start a chat with someone who has not written",
			"post a status",
			"forward a message",
			"delete other people's messages",
			"join a group",
			"mark messages as read, show typing or appear online",
			"send into a group without asking",
		},
	}
}

func (s *Server) call(ctx context.Context, tool string, a args, contextJSON []byte) (any, error) {
	if tool == "about" {
		return s.about(), nil
	}
	known := tool == contract.ConnectTool
	for _, t := range Tools {
		known = known || t == tool
	}
	if !known {
		return nil, contract.Fail("unknown_tool", "Unknown tool: %s.", tool)
	}
	sess, err := s.sessionFor(ctx, contextJSON)
	if err != nil {
		return nil, err
	}
	// The file of a file tool is taken off the shelf whatever comes of the
	// call: it is sent once or not at all.
	var file session.FileArgs
	if rules.SendsFile(tool) {
		up, fail := s.uploads.take(a[contract.FileArgument])
		if fail != nil {
			return nil, fail
		}
		file = session.FileArgs{Data: up.data, Filename: up.filename, MimeType: up.mimeType, AsDocument: a.flag("as_document")}
	}
	switch tool {
	case contract.ConnectTool:
		return sess.Link(ctx, contract.ReadConnectCall(a))
	case "watch_messages":
		return sess.Poll(ctx, a.text("kind"), a.text("cursor"))
	case "get_message":
		return sess.GetMessage(ctx, a.text("message"))
	case "read_chat":
		return sess.ReadChat(ctx, a.text("chat_id"), a.number("limit"), a.text("before"))
	case "list_chats":
		return sess.ListChats(ctx, a.number("limit"))
	case "find_chat":
		return sess.FindChat(ctx, a.text("query"), a.number("limit"))
	case "describe_chat":
		return sess.DescribeChat(ctx, a.text("chat_id"))
	case rules.ToolSendDirect, rules.ToolSendGroup:
		return sess.Send(ctx, tool, session.SendArgs{
			ChatID:  a.text(contract.RecipientArgument),
			Text:    a.text(contract.DraftArgument),
			ReplyTo: a.text("reply_to"),
			Quote:   a.flag("quote"),
		})
	case rules.ToolSendFileDirect, rules.ToolSendFileGroup:
		return sess.SendFile(ctx, tool, session.SendArgs{
			ChatID:  a.text(contract.RecipientArgument),
			Text:    a.text(contract.DraftArgument),
			ReplyTo: a.text("reply_to"),
			Quote:   a.flag("quote"),
		}, file)
	case "delete_sent_message":
		return sess.DeleteSent(ctx, a.text(contract.DeleteArgument))
	}
	return nil, contract.Fail("unknown_tool", "Unknown tool: %s.", tool)
}

// Invoke runs one tool call.
func (s *Server) Invoke(ctx context.Context, req *pb.InvokeRequest) (*pb.InvokeResponse, error) {
	a, ok := decode(req.GetArgsJson())
	if !ok {
		return &pb.InvokeResponse{Error: "invalid_arguments: The tool arguments are not valid JSON."}, nil
	}
	// Under the server's limit for one call.
	ctx, cancel := context.WithTimeout(ctx, 100*time.Second)
	defer cancel()
	result, err := s.call(ctx, req.GetToolName(), a, req.GetContextJson())
	// The link is gone: a successful result with the reserved key, so the
	// server stops calling and asks the person to link again.
	if gone, ok := contract.AsGone(err); ok {
		result, err = gone.Result(), nil
	}
	if err != nil {
		var f *contract.Failure
		if !errors.As(err, &f) {
			log.Printf("%s: %v", req.GetToolName(), err)
		}
		return &pb.InvokeResponse{Error: contract.ErrorText(req.GetToolName(), err)}, nil
	}
	body, err := json.Marshal(result)
	if err != nil {
		log.Printf("%s: %v", req.GetToolName(), err)
		return &pb.InvokeResponse{Error: contract.ErrorText(req.GetToolName(), err)}, nil
	}
	return &pb.InvokeResponse{ResultJson: body}, nil
}

// StreamInvoke holds watch_messages open; every other tool answers with
// one chunk.
func (s *Server) StreamInvoke(req *pb.InvokeRequest, stream pb.Capability_StreamInvokeServer) error {
	ctx := stream.Context()
	if req.GetToolName() != "watch_messages" {
		resp, _ := s.Invoke(ctx, req)
		if resp.GetError() != "" {
			return stream.Send(&pb.InvokeChunk{Error: resp.GetError(), Done: true})
		}
		return stream.Send(&pb.InvokeChunk{Data: resp.GetResultJson(), Done: true})
	}
	a, ok := decode(req.GetArgsJson())
	if !ok {
		return stream.Send(&pb.InvokeChunk{Error: "invalid_arguments: The tool arguments are not valid JSON.", Done: true})
	}
	sess, err := s.sessionFor(ctx, req.GetContextJson())
	if err == nil {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			select {
			case <-s.closing:
				cancel()
			case <-ctx.Done():
			}
		}()
		err = sess.Watch(ctx, args(a).text("kind"), args(a).text("cursor"), func(chunk map[string]any) error {
			body, err := json.Marshal(chunk)
			if err != nil {
				return err
			}
			return stream.Send(&pb.InvokeChunk{Data: body})
		})
	}
	if gone, ok := contract.AsGone(err); ok {
		// The last chunk says the link is gone; the server lets the stream
		// go and does not open it again until the person linked again.
		body, _ := json.Marshal(gone.Result())
		return stream.Send(&pb.InvokeChunk{Data: body, Done: true})
	}
	if err != nil {
		var f *contract.Failure
		if !errors.As(err, &f) {
			if ctx.Err() != nil {
				return nil // the caller let go
			}
			log.Printf("watch_messages: %v", err)
		}
		return stream.Send(&pb.InvokeChunk{Error: contract.ErrorText("watch_messages", err), Done: true})
	}
	return nil
}

func init() {
	log.SetOutput(os.Stdout)
	log.SetFlags(log.LstdFlags | log.LUTC)
}
