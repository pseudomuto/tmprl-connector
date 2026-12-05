package sitedetails

import (
	"context"
	"log/slog"
	"time"

	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"go.temporal.io/api/operatorservice/v1"
	"go.temporal.io/api/workflowservice/v1"
)

type (
	// Collector gathers the report from a cluster's APIs. Dial builds one.
	Collector struct {
		Frontend   workflowservice.WorkflowServiceClient
		Operator   operatorservice.OperatorServiceClient
		Admin      NodeCounter // nil means not available
		Prometheus PromQuerier // nil when not configured
		Selector   string
		Window     time.Duration
		Now        func() time.Time
		Log        *slog.Logger
	}

	// NodeCounter counts the cluster's nodes per role (service name).
	NodeCounter interface {
		NodeCounts(ctx context.Context) (map[string]int, error)
	}

	// PromQuerier is the part of the Prometheus API the report uses.
	PromQuerier interface {
		Query(
			ctx context.Context,
			query string,
			ts time.Time,
			opts ...promv1.Option,
		) (model.Value, promv1.Warnings, error)
	}
)
