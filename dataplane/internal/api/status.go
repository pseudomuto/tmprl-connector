package api

import (
	"context"

	"github.com/go-logr/logr"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/status/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// StatusService implements the status.v1.StatusService gRPC API.
//
// For now a heartbeat is only logged, with the caller's account and site from
// its tenant. The site isn't checked against the control plane, which the
// data plane can't reach.
//
// Requests are validated by the Server's protovalidate interceptor before they
// reach these methods, and the policy has already required a site.
type StatusService struct {
	status.UnimplementedStatusServiceServer

	logger logr.Logger
}

// Heartbeat logs that the calling site's operator is alive.
func (s *StatusService) Heartbeat(ctx context.Context, r *status.HeartbeatRequest) (*status.HeartbeatResponse, error) {
	t, _ := identity.TenantFromContext(ctx)
	s.logger.Info("heartbeat",
		"account", t.AccountID,
		"site", t.Principal.Name,
		"operatorVersion", r.GetOperatorVersion(),
	)

	return &status.HeartbeatResponse{}, nil
}
