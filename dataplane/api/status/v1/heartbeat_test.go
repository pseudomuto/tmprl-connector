package status_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/status/v1"
)

func TestHeartbeatRequestValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		req     *status.HeartbeatRequest
		wantErr bool
		field   string
	}{
		{name: "no operator version", req: status.HeartbeatRequest_builder{}.Build()},
		{name: "an operator version", req: status.HeartbeatRequest_builder{OperatorVersion: new("v1.2.3")}.Build()},
		{
			name: "a 64 char operator version",
			req:  status.HeartbeatRequest_builder{OperatorVersion: new(strings.Repeat("a", 64))}.Build(),
		},
		{
			name:    "a 65 char operator version",
			req:     status.HeartbeatRequest_builder{OperatorVersion: new(strings.Repeat("a", 65))}.Build(),
			wantErr: true,
			field:   "operator_version",
		},
		{name: "no allowed images", req: status.HeartbeatRequest_builder{AllowedImages: []string{}}.Build()},
		{name: "tasks enabled", req: status.HeartbeatRequest_builder{TasksEnabled: new(true)}.Build()},
		{name: "100 allowed images", req: status.HeartbeatRequest_builder{AllowedImages: images(100)}.Build()},
		{
			name:    "101 allowed images",
			req:     status.HeartbeatRequest_builder{AllowedImages: images(101)}.Build(),
			wantErr: true,
			field:   "allowed_images",
		},
		{
			name:    "an image without a digest",
			req:     status.HeartbeatRequest_builder{AllowedImages: []string{"ghcr.io/acme/app:v1"}}.Build(),
			wantErr: true,
			field:   "allowed_images",
		},
		{
			name:    "an image with an uppercase digest",
			req:     status.HeartbeatRequest_builder{AllowedImages: []string{"ghcr.io/acme/app@sha256:" + strings.Repeat("A", 64)}}.Build(),
			wantErr: true,
			field:   "allowed_images",
		},
		{
			name:    "an image with a 63 hex digest",
			req:     status.HeartbeatRequest_builder{AllowedImages: []string{"ghcr.io/acme/app@sha256:" + strings.Repeat("a", 63)}}.Build(),
			wantErr: true,
			field:   "allowed_images",
		},
		{
			name:    "an image over 512 characters",
			req:     status.HeartbeatRequest_builder{AllowedImages: []string{strings.Repeat("a", 512) + "@sha256:" + strings.Repeat("a", 64)}}.Build(),
			wantErr: true,
			field:   "allowed_images",
		},
		{name: "no health", req: status.HeartbeatRequest_builder{}.Build()},
		{name: "one healthy check with a zero age", req: withHealth(durationpb.New(0), check("frontend", status.HealthState_HEALTH_STATE_HEALTHY, "ok"))},
		{name: "32 checks", req: withHealth(durationpb.New(time.Second), checks(32)...)},
		{name: "a 256 character reason",
			req: withHealth(durationpb.New(0), check("frontend", status.HealthState_HEALTH_STATE_DEGRADED, strings.Repeat("é", 256)))},
		{name: "no checks", req: withHealth(durationpb.New(0)), wantErr: true, field: "health"},
		{name: "33 checks", req: withHealth(durationpb.New(0), checks(33)...), wantErr: true, field: "health"},
		{name: "no age", req: withHealth(nil, check("frontend", status.HealthState_HEALTH_STATE_HEALTHY, "")),
			wantErr: true, field: "health"},
		{name: "a negative age", req: withHealth(durationpb.New(-time.Second), check("frontend", status.HealthState_HEALTH_STATE_HEALTHY, "")),
			wantErr: true, field: "health"},
		{name: "an uppercase check name", req: withHealth(durationpb.New(0), check("Frontend", status.HealthState_HEALTH_STATE_HEALTHY, "")),
			wantErr: true, field: "health"},
		{name: "no check name", req: withHealth(durationpb.New(0), status.SiteHealth_Check_builder{
			State: status.HealthState_HEALTH_STATE_HEALTHY.Enum()}.Build()), wantErr: true, field: "health"},
		{name: "an empty check name", req: withHealth(durationpb.New(0), check("", status.HealthState_HEALTH_STATE_HEALTHY, "")),
			wantErr: true, field: "health"},
		{name: "an unspecified state", req: withHealth(durationpb.New(0), check("frontend", status.HealthState_HEALTH_STATE_UNSPECIFIED, "")),
			wantErr: true, field: "health"},
		{name: "no state", req: withHealth(durationpb.New(0), status.SiteHealth_Check_builder{Name: new("frontend")}.Build()),
			wantErr: true, field: "health"},
		{name: "an undefined state", req: withHealth(durationpb.New(0), check("frontend", status.HealthState(99), "")),
			wantErr: true, field: "health"},
		{name: "a 257 character reason",
			req:     withHealth(durationpb.New(0), check("frontend", status.HealthState_HEALTH_STATE_DEGRADED, strings.Repeat("é", 257))),
			wantErr: true, field: "health"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := protovalidate.Validate(tt.req)
			if !tt.wantErr {
				require.NoError(t, err)
				return
			}

			valErr, ok := errors.AsType[*protovalidate.ValidationError](err)
			require.True(t, ok, "expected a *protovalidate.ValidationError, got: %v", err)
			require.NotEmpty(t, valErr.Violations)
			for _, v := range valErr.Violations {
				require.Equal(t, tt.field, v.Proto.GetField().GetElements()[0].GetFieldName(), "violation: %v", v.Proto)
			}
		})
	}
}

// images returns n distinct, valid image references.
func images(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("ghcr.io/acme/app%d@sha256:%s", i, strings.Repeat("a", 64))
	}
	return out
}

func TestHeartbeatResponseCarriesDeliveries(t *testing.T) {
	t.Parallel()

	resp := status.HeartbeatResponse_builder{
		Tasks: []*status.DeliveredTask{status.DeliveredTask_builder{
			Id:       new("t1"),
			Kind:     new("noop"),
			Manifest: []byte(`{}`),
			Permissions: []*status.Permission{status.Permission_builder{
				Verb: new("get"), Group: new(""), Resource: new("pods"), Name: new("p"),
			}.Build()},
			Retention: durationpb.New(time.Hour),
		}.Build()},
		CancelTaskIds: []string{"t2"},
	}.Build()

	require.Len(t, resp.GetTasks(), 1)
	require.Equal(t, "noop", resp.GetTasks()[0].GetKind())
	require.Equal(t, "pods", resp.GetTasks()[0].GetPermissions()[0].GetResource())
	require.Equal(t, time.Hour, resp.GetTasks()[0].GetRetention().AsDuration())
	require.Equal(t, []string{"t2"}, resp.GetCancelTaskIds())
}

// withHealth returns a heartbeat carrying health with age and checks; a nil
// age leaves it unset.
func withHealth(age *durationpb.Duration, checks ...*status.SiteHealth_Check) *status.HeartbeatRequest {
	return status.HeartbeatRequest_builder{
		Health: status.SiteHealth_builder{Age: age, Checks: checks}.Build(),
	}.Build()
}

func check(name string, state status.HealthState, reason string) *status.SiteHealth_Check {
	return status.SiteHealth_Check_builder{Name: new(name), State: state.Enum(), Reason: new(reason)}.Build()
}

// checks returns n healthy checks with distinct names.
func checks(n int) []*status.SiteHealth_Check {
	out := make([]*status.SiteHealth_Check, n)
	for i := range out {
		out[i] = check(fmt.Sprintf("check-%d", i), status.HealthState_HEALTH_STATE_HEALTHY, "")
	}
	return out
}
