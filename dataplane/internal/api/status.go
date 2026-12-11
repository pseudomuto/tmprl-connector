package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/status/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
)

// msgHeartbeatUnavailable is what callers see when the heartbeat can't be
// recorded. It is fixed so Temporal's errors never reach them.
const msgHeartbeatUnavailable = "couldn't record the heartbeat, try again later"

// healthStates maps each wire health state to the shared one; a test pins
// it to sitehealth.States().
var healthStates = map[status.HealthState]sitehealth.State{
	status.HealthState_HEALTH_STATE_UNKNOWN:   sitehealth.Unknown,
	status.HealthState_HEALTH_STATE_HEALTHY:   sitehealth.Healthy,
	status.HealthState_HEALTH_STATE_DEGRADED:  sitehealth.Degraded,
	status.HealthState_HEALTH_STATE_UNHEALTHY: sitehealth.Unhealthy,
}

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
// Internal for a request without a site tenant, which the policy never lets
// through, FailedPrecondition for a site the control plane doesn't know, and
// Unavailable when the workflow can't be reached, including when the
// caller's deadline leaves less than deadlineMargin to try. The response
// carries the site's deliveries: its pending tasks and the delivered ones to
// cancel. Messages are fixed: the cause is only logged, so Temporal's address
// and errors never reach the caller.
func (s *StatusService) Heartbeat(ctx context.Context, r *status.HeartbeatRequest) (*status.HeartbeatResponse, error) {
	// The policy guarantees a site tenant; fail closed if that ever breaks
	// rather than send a heartbeat as an empty account or site.
	t, ok := identity.TenantFromContext(ctx)
	if !ok || t.AccountID == "" || t.Principal.Name == "" {
		s.logger.Error(nil, "heartbeat without a site tenant")
		return nil, grpcstatus.Error(codes.Internal, "internal error")
	}
	site := t.Principal.Name

	health, err := heartbeatHealth(r)
	if err != nil {
		s.logger.Info("heartbeat with invalid site health", "account", t.AccountID, "site", site,
			"error", err.Error())
		return nil, grpcstatus.Error(codes.InvalidArgument, "invalid site health")
	}

	logArgs := []any{"account", t.AccountID, "site", site, "operatorVersion", r.GetOperatorVersion()}
	if health != nil {
		logArgs = append(logArgs, "health", sitehealth.Overall(health.Checks))
	}
	s.logger.Info("heartbeat", logArgs...)

	ctx, cancel, ok := temporalContext(ctx)
	if !ok {
		s.logger.Info("not enough time left on the caller's deadline to send the heartbeat",
			"account", t.AccountID, "site", site)
		return nil, grpcstatus.Error(codes.Unavailable, msgHeartbeatUnavailable)
	}
	defer cancel()

	res, err := s.heartbeats.Heartbeat(ctx, t.AccountID, site, sitewf.Heartbeat{
		OperatorVersion: r.GetOperatorVersion(),
		TasksEnabled:    r.GetTasksEnabled(),
		AllowedImages:   r.GetAllowedImages(),
		Health:          health,
	})
	switch {
	case err == nil:
		return heartbeatResponse(res), nil
	case errors.Is(err, sitewf.ErrUnknownSite):
		s.logger.Info("heartbeat from an unregistered site", "account", t.AccountID, "site", site)
		return nil, grpcstatus.Error(codes.FailedPrecondition, "site isn't registered on the control plane")
	default:
		s.logger.Error(err, "sending heartbeat to the site workflow", "account", t.AccountID, "site", site)
		return nil, grpcstatus.Error(codes.Unavailable, msgHeartbeatUnavailable)
	}
}

// heartbeatResponse maps the site workflow's deliveries to the response the
// site receives. Every field of a delivery and its permissions is set, empty
// ones included; retention stays unset when the task uses the site's default.
func heartbeatResponse(res *sitewf.HeartbeatResult) *status.HeartbeatResponse {
	tasks := make([]*status.DeliveredTask, 0, len(res.Tasks))
	for _, d := range res.Tasks {
		perms := make([]*status.Permission, 0, len(d.Permissions))
		for _, p := range d.Permissions {
			perms = append(perms, status.Permission_builder{
				Verb:     &p.Verb,
				Group:    &p.Group,
				Resource: &p.Resource,
				Name:     &p.Name,
			}.Build())
		}

		var retention *durationpb.Duration
		if d.Retention != nil {
			retention = durationpb.New(*d.Retention)
		}

		tasks = append(tasks, status.DeliveredTask_builder{
			Id:          &d.ID,
			Kind:        &d.Kind,
			Manifest:    d.Manifest,
			Permissions: perms,
			Retention:   retention,

			TemporalAccess: &d.TemporalAccess,
		}.Build())
	}

	return status.HeartbeatResponse_builder{
		Tasks:         tasks,
		CancelTaskIds: res.Cancel,
	}.Build()
}

// heartbeatHealth turns r's site health into the site workflow's, checked
// with sitehealth.Validate (the proto's rules don't cover every one, such as
// the monitor check standing alone). It's nil when r carries none.
func heartbeatHealth(r *status.HeartbeatRequest) (*sitewf.Health, error) {
	if !r.HasHealth() {
		return nil, nil
	}

	h := r.GetHealth()
	checks := make([]sitehealth.Check, 0, len(h.GetChecks()))
	for _, c := range h.GetChecks() {
		state, ok := healthStates[c.GetState()]
		if !ok {
			return nil, fmt.Errorf("check %q has an unknown state %v", c.GetName(), c.GetState())
		}
		checks = append(checks, sitehealth.Check{Name: c.GetName(), State: state, Reason: c.GetReason()})
	}
	if err := sitehealth.Validate(checks); err != nil {
		return nil, err
	}
	return &sitewf.Health{Age: h.GetAge().AsDuration(), Checks: checks}, nil
}
