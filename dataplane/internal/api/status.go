package api

import (
	"context"
	"errors"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/status/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
)

const (
	// heartbeatTimeout bounds how long a heartbeat waits on Temporal, so a
	// down or slow cluster fails the RPC rather than hanging the operator. It
	// is the bound for callers that send no deadline; a caller's own deadline
	// shortens it (see deadlineMargin).
	heartbeatTimeout = 5 * time.Second

	// deadlineMargin is how much of a caller's remaining deadline the
	// Temporal call leaves unused. gRPC propagates the client's deadline, so
	// without it the client's own deadline fires first and it sees
	// DeadlineExceeded instead of the Unavailable error this service returns.
	deadlineMargin = 2 * time.Second
)

// msgHeartbeatUnavailable is what callers see when the heartbeat can't be
// recorded. It is fixed so Temporal's errors never reach them.
const msgHeartbeatUnavailable = "couldn't record the heartbeat, try again later"

// StatusService implements the status.v1.StatusService gRPC API.
//
// A heartbeat is sent to the calling site's workflow on the control plane's
// worker, which records it and starts the workflow if it isn't running. The
// account and site come only from the caller's tenant, never the request. The
// data plane never talks to the control plane's database, so the workflow
// decides whether the site exists.
//
// Requests are validated by the Server's protovalidate interceptor before they
// reach these methods, and the policy has already required a site.
type StatusService struct {
	status.UnimplementedStatusServiceServer

	heartbeats heartbeater
	logger     logr.Logger
}

// Heartbeat sends the calling site's heartbeat to its workflow. It returns
// FailedPrecondition for a site the control plane doesn't know and Unavailable
// when the workflow can't be reached, including when the caller's deadline
// leaves less than deadlineMargin to try. Messages are fixed: the cause is only
// logged, so Temporal's address and errors never reach the caller.
func (s *StatusService) Heartbeat(ctx context.Context, r *status.HeartbeatRequest) (*status.HeartbeatResponse, error) {
	t, _ := identity.TenantFromContext(ctx)
	site := t.Principal.Name
	s.logger.Info("heartbeat",
		"account", t.AccountID,
		"site", site,
		"operatorVersion", r.GetOperatorVersion(),
	)

	// Leave the caller time to receive our answer: bound the Temporal call to
	// less than the caller's remaining deadline, and fail fast when there
	// isn't enough left to try.
	timeout := heartbeatTimeout
	if dl, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(dl)-deadlineMargin)
	}
	if timeout <= 0 {
		s.logger.Info("not enough time left on the caller's deadline to send the heartbeat",
			"account", t.AccountID, "site", site)
		return nil, grpcstatus.Error(codes.Unavailable, msgHeartbeatUnavailable)
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	_, err := s.heartbeats.Heartbeat(ctx, t.AccountID, site, sitewf.Heartbeat{
		OperatorVersion: r.GetOperatorVersion(),
		TasksEnabled:    r.GetTasksEnabled(),
		AllowedImages:   r.GetAllowedImages(),
	})
	switch {
	case err == nil:
		return &status.HeartbeatResponse{}, nil
	case errors.Is(err, sitewf.ErrUnknownSite):
		s.logger.Info("heartbeat from an unregistered site", "account", t.AccountID, "site", site)
		return nil, grpcstatus.Error(codes.FailedPrecondition, "site isn't registered on the control plane")
	default:
		s.logger.Error(err, "sending heartbeat to the site workflow", "account", t.AccountID, "site", site)
		return nil, grpcstatus.Error(codes.Unavailable, msgHeartbeatUnavailable)
	}
}
