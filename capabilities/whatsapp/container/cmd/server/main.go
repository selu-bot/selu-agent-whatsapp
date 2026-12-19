// The capability's server: gRPC on 0.0.0.0:50051.
package main

import (
	"context"

	"selu-agent-whatsapp/internal/config"
	"selu-agent-whatsapp/internal/link"
	"selu-agent-whatsapp/internal/server"
	"selu-agent-whatsapp/internal/store"
	"selu-agent-whatsapp/internal/wa"
)

func main() {
	cfg := config.FromEnv()
	server.Run(server.New(cfg, func(ctx context.Context, st *store.Store, cfg config.Config) (link.Link, error) {
		return wa.New(ctx, st.DB(), store.Driver, cfg.DeviceName)
	}))
}
