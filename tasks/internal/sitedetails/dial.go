package sitedetails

import (
	"context"
	"io"
	"log/slog"
	"time"

	"go.temporal.io/api/operatorservice/v1"
	"go.temporal.io/api/workflowservice/v1"

	"github.com/pseudomuto/tmprl-connector/internal/temporalconn"
)

// Dial connects to the frontend and, when cfg.PrometheusURL is set, builds a
// Prometheus client. The gRPC connection is lazy, so a bad address surfaces
// on the first call, not here. Closing the returned Closer closes the
// connection. The Collector logs to slog.Default, and its Admin calls the
// server's AdminService over the frontend's connection.
//
// Targets come only from cfg, and proxy settings in the environment are
// ignored for both the gRPC and Prometheus connections (temporalconn).
func Dial(_ context.Context, cfg Config) (*Collector, io.Closer, error) {
	var prom PromQuerier
	if cfg.PrometheusURL != "" {
		p, err := temporalconn.Prometheus(cfg.conn())
		if err != nil {
			return nil, nil, err
		}
		prom = p
	}

	conn, err := temporalconn.Frontend(cfg.conn())
	if err != nil {
		return nil, nil, err
	}

	return &Collector{
		Frontend:   workflowservice.NewWorkflowServiceClient(conn),
		Operator:   operatorservice.NewOperatorServiceClient(conn),
		Admin:      NewNodeCounter(conn),
		Prometheus: prom,
		Selector:   cfg.PrometheusSelector,
		Window:     cfg.Window,
		Now:        time.Now,
		Log:        slog.Default(),
	}, conn, nil
}
