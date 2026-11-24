package apiserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/go-logr/logr"
)

// healthReadHeaderTimeout bounds how long the health listener waits for a
// request's headers, so a slow client can't hold a connection open.
const healthReadHeaderTimeout = 5 * time.Second

// ListenAndServe serves srv on addr until ctx is canceled, and its
// HealthHandler on healthAddr unless that's empty. The health server stays up
// until Serve returns, so /readyz reports 503 for the whole graceful drain
// before it goes away.
//
// It returns nil after a shutdown triggered by ctx, or the error that stopped
// the server otherwise.
func ListenAndServe(ctx context.Context, srv *Server, addr, healthAddr string, log logr.Logger) error {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", addr, err)
	}

	var health *http.Server
	if healthAddr != "" {
		healthLis, err := net.Listen("tcp", healthAddr)
		if err != nil {
			_ = lis.Close()
			return fmt.Errorf("listening for health checks on %s: %w", healthAddr, err)
		}
		health = &http.Server{Handler: srv.HealthHandler(), ReadHeaderTimeout: healthReadHeaderTimeout}
		go func() {
			if err := health.Serve(healthLis); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error(err, "health check server exited")
			}
		}()
		log.Info("serving health checks", "address", healthLis.Addr().String())
	}

	log.Info("serving gRPC", "address", lis.Addr().String())
	err = srv.Serve(ctx, lis)
	if health != nil {
		_ = health.Close()
	}
	return err
}
