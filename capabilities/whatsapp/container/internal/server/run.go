package server

import (
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"

	"selu-agent-whatsapp/internal/pb"
)

// Run serves the capability over gRPC on WA_LISTEN (0.0.0.0:50051) until
// the process is told to stop.
func Run(srv *Server) {
	// What the store writes is for this process only.
	syscall.Umask(0o077)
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
