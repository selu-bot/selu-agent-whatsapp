// probe calls one tool of a running capability container and prints what
// comes back.  It is in the image so the container can be tried without
// any other tool:
//
//	docker exec <container> /probe -tool about
//	docker exec <container> /probe -tool list_chats -context '{"store":{"key":"<base64, 32 bytes>"}}'
//	docker exec <container> /probe -tool watch_messages -stream -context '…'
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"selu-agent-whatsapp/internal/pb"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:50051", "address of the capability")
	tool := flag.String("tool", "", "tool to call; without one, only the health check")
	args := flag.String("args", "{}", "arguments as JSON")
	callContext := flag.String("context", "", "context_json as JSON: what the server tells about the call, with the key of the store")
	stream := flag.Bool("stream", false, "call through StreamInvoke and print every chunk")
	wait := flag.Duration("wait", 20*time.Second, "how long to wait for an answer (a stream: how long to listen)")
	flag.Parse()

	conn, err := grpc.NewClient(*addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		fail(err)
	}
	defer conn.Close()
	client := pb.NewCapabilityClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), *wait)
	defer cancel()

	health, err := client.Healthcheck(ctx, &pb.HealthRequest{})
	if err != nil {
		fail(err)
	}
	if *tool == "" {
		fmt.Printf("ready=%v %s\n", health.Ready, health.Message)
		return
	}
	req := &pb.InvokeRequest{ToolName: *tool, ArgsJson: []byte(*args), ContextJson: []byte(*callContext),
		SessionId: "probe", ThreadId: "probe", CapabilityId: "whatsapp"}
	if !*stream {
		resp, err := client.Invoke(ctx, req)
		if err != nil {
			fail(err)
		}
		if resp.Error != "" {
			fmt.Printf("error: %s\n", resp.Error)
			os.Exit(2)
		}
		fmt.Printf("%s\n", resp.ResultJson)
		return
	}
	s, err := client.StreamInvoke(ctx, req)
	if err != nil {
		fail(err)
	}
	for {
		chunk, err := s.Recv()
		if err == io.EOF || ctx.Err() != nil {
			return
		}
		if err != nil {
			fail(err)
		}
		if chunk.Error != "" {
			fmt.Printf("error: %s\n", chunk.Error)
			os.Exit(2)
		}
		fmt.Printf("%s\n", chunk.Data)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
