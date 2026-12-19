// The capability's server: gRPC on 0.0.0.0:50051.
package main

import (
	"context"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"

	"selu-agent-whatsapp/internal/config"
	"selu-agent-whatsapp/internal/link"
	"selu-agent-whatsapp/internal/pb"
	"selu-agent-whatsapp/internal/server"
	"selu-agent-whatsapp/internal/store"
	"selu-agent-whatsapp/internal/wa"
)

func main() {
	// What the store writes is for this process only.
	syscall.Umask(0o077)
	cfg := config.FromEnv()
	srv := server.New(cfg, func(ctx context.Context, st *store.Store, cfg config.Config) (link.Link, error) {
		return wa.New(ctx, st.DB(), store.Driver, cfg.DeviceName)
	})

	addr := os.Getenv("WA_LISTEN")
	if addr == "" {
		addr = "0.0.0.0:50051"
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	g := grpc.NewServer(
		grpc.MaxRecvMsgSize(16<<20),
		grpc.MaxSendMsgSize(16<<20),
		// The server pings an open listener stream every few minutes.
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 30 * time.Second, PermitWithoutStream: true}),
	)
	pb.RegisterCapabilityServer(g, srv)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-stop
		log.Print("stopping")
		// Streams end, the link disconnects, the store closes; then gRPC.
		srv.Close()
		done := make(chan struct{})
		go func() { g.GracefulStop(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			g.Stop()
		}
	}()

	log.Printf("whatsapp capability listening on %s", addr)
	if err := g.Serve(lis); err != nil {
		log.Fatalf("serve: %v", err)
	}
}
