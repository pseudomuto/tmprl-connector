package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	statusv1 "github.com/pseudomuto/tmprl-connector/dataplane/api/status/v1"
	"github.com/pseudomuto/tmprl-connector/dataplane/internal/api"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
)

// fakeHeartbeats records the heartbeats it receives and returns err.
type fakeHeartbeats struct {
	mu       sync.Mutex
	err      error
	account  string
	site     string
	hb       sitewf.Heartbeat
	deadline time.Time
	hasDL    bool
	calls    int
	// block makes Heartbeat wait for its context, like a hung Temporal call.
	block bool
	// result is what Heartbeat returns on success; nil means no deliveries.
	result *sitewf.HeartbeatResult
}

func (f *fakeHeartbeats) Heartbeat(ctx context.Context, accountID, siteID string,
	hb sitewf.Heartbeat) (*sitewf.HeartbeatResult, error) {
	f.mu.Lock()
	f.calls++
	f.account, f.site, f.hb = accountID, siteID, hb
	f.deadline, f.hasDL = ctx.Deadline()
	block, err, result := f.block, f.err, f.result
	f.mu.Unlock()

	if block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	if result == nil {
		return &sitewf.HeartbeatResult{}, nil
	}
	return result, nil
}

func TestHeartbeatGoesToTheSiteWorkflow(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	fake := &fakeHeartbeats{}
	cfg := config(t, env)
	cfg.Heartbeats = fake
	addr := startServer(t, cfg)
	site := env.Issuing.IssueSite(t, "acmeco", "gcp-1")

	conn := servertest.Dial(t, addr, env.ClientTLS(&site))
	_, err := statusv1.NewStatusServiceClient(conn).Heartbeat(t.Context(), statusv1.HeartbeatRequest_builder{
		OperatorVersion: new("v1.2.3"),
		TasksEnabled:    new(true),
		AllowedImages:   []string{"ghcr.io/acme/app@sha256:" + strings.Repeat("a", 64)},
	}.Build())
	require.NoError(t, err)

	fake.mu.Lock()
	defer fake.mu.Unlock()
	require.Equal(t, "acmeco", fake.account)
	require.Equal(t, "gcp-1", fake.site)
	require.Equal(t, sitewf.Heartbeat{
		OperatorVersion: "v1.2.3",
		TasksEnabled:    true,
		AllowedImages:   []string{"ghcr.io/acme/app@sha256:" + strings.Repeat("a", 64)},
	}, fake.hb)
	require.True(t, fake.hasDL, "the heartbeat context has no deadline")
	require.Positive(t, time.Until(fake.deadline))
	require.LessOrEqual(t, time.Until(fake.deadline), 5*time.Second)
}

func TestHeartbeatDeliversTasks(t *testing.T) {
	t.Parallel()

	week := 7 * 24 * time.Hour
	tests := []struct {
		name   string
		result *sitewf.HeartbeatResult
		want   *statusv1.HeartbeatResponse
	}{
		{
			name:   "no deliveries is an empty response",
			result: &sitewf.HeartbeatResult{},
			want:   statusv1.HeartbeatResponse_builder{}.Build(),
		},
		{
			name: "tasks carry their manifest, permissions, retention, and Temporal access",
			result: &sitewf.HeartbeatResult{
				Tasks: []sitewf.Delivery{
					{
						ID:       "0b8e7c9e-3f0a-4d38-9d43-6f1c2f8c1a11",
						Kind:     "noop",
						Manifest: json.RawMessage(`{"apiVersion":"batch/v1","kind":"Job"}`),
						Permissions: []sitewf.Permission{
							{Verb: "get", Resource: "pods"},
							{Verb: "list", Group: "apps", Resource: "deployments", Name: "web"},
						},
						Retention:      &week,
						TemporalAccess: true,
					},
					{
						ID:       "5d1f4a2b-8c3e-4f6a-9b7d-2e1c0a9f8b7c",
						Kind:     "noop",
						Manifest: json.RawMessage(`{}`),
					},
				},
				Cancel: []string{"9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"},
			},
			want: statusv1.HeartbeatResponse_builder{
				Tasks: []*statusv1.DeliveredTask{
					statusv1.DeliveredTask_builder{
						Id:       new("0b8e7c9e-3f0a-4d38-9d43-6f1c2f8c1a11"),
						Kind:     new("noop"),
						Manifest: []byte(`{"apiVersion":"batch/v1","kind":"Job"}`),
						Permissions: []*statusv1.Permission{
							statusv1.Permission_builder{Verb: new("get"), Group: new(""), Resource: new("pods"), Name: new("")}.Build(),
							statusv1.Permission_builder{
								Verb: new("list"), Group: new("apps"), Resource: new("deployments"), Name: new("web"),
							}.Build(),
						},
						Retention:      durationpb.New(week),
						TemporalAccess: new(true),
					}.Build(),
					statusv1.DeliveredTask_builder{
						Id:             new("5d1f4a2b-8c3e-4f6a-9b7d-2e1c0a9f8b7c"),
						Kind:           new("noop"),
						Manifest:       []byte(`{}`),
						TemporalAccess: new(false),
					}.Build(),
				},
				CancelTaskIds: []string{"9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"},
			}.Build(),
		},
		{
			name:   "cancellations come without tasks",
			result: &sitewf.HeartbeatResult{Cancel: []string{"9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"}},
			want: statusv1.HeartbeatResponse_builder{
				CancelTaskIds: []string{"9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"},
			}.Build(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := servertest.NewEnv(t)
			cfg := config(t, env)
			cfg.Heartbeats = &fakeHeartbeats{result: tt.result}
			addr := startServer(t, cfg)

			conn := servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))
			resp, err := statusv1.NewStatusServiceClient(conn).Heartbeat(t.Context(),
				statusv1.HeartbeatRequest_builder{TasksEnabled: new(true)}.Build())
			require.NoError(t, err)
			require.True(t, proto.Equal(tt.want, resp), "want %v, got %v", tt.want, resp)
		})
	}
}

func TestHeartbeatAnswersBeforeTheCallersDeadline(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		callerLimit time.Duration
		wantWithin  time.Duration
		wantCalled  bool
	}{
		{
			name:        "a hung Temporal call fails before the operator's 10s deadline",
			callerLimit: 10 * time.Second,
			wantWithin:  7 * time.Second,
			wantCalled:  true,
		},
		{
			name:        "a caller with less time than the margin fails fast",
			callerLimit: time.Second,
			wantWithin:  500 * time.Millisecond,
			wantCalled:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := servertest.NewEnv(t)
			fake := &fakeHeartbeats{block: true}
			cfg := config(t, env)
			cfg.Heartbeats = fake
			addr := startServer(t, cfg)

			conn := servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))
			ctx, cancel := context.WithTimeout(t.Context(), tt.callerLimit)
			defer cancel()

			start := time.Now()
			_, err := statusv1.NewStatusServiceClient(conn).Heartbeat(ctx, statusv1.HeartbeatRequest_builder{}.Build())
			elapsed := time.Since(start)

			st, ok := status.FromError(err)
			require.True(t, ok, "expected a gRPC status error, got: %v", err)
			require.Equal(t, codes.Unavailable, st.Code(), "got: %v", err)
			require.Equal(t, "couldn't record the heartbeat, try again later", st.Message())
			require.Less(t, elapsed, tt.wantWithin)

			fake.mu.Lock()
			defer fake.mu.Unlock()
			require.Equal(t, tt.wantCalled, fake.calls > 0)
		})
	}
}

func TestHeartbeatMapsWorkflowErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		err         error
		wantCode    codes.Code
		wantMessage string
	}{
		{
			name:        "an unknown site is a failed precondition",
			err:         sitewf.ErrUnknownSite,
			wantCode:    codes.FailedPrecondition,
			wantMessage: "site isn't registered on the control plane",
		},
		{
			name:        "any other error is unavailable without its cause",
			err:         errors.New("dial tcp 10.0.0.5:7233: refused"),
			wantCode:    codes.Unavailable,
			wantMessage: "couldn't record the heartbeat, try again later",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := servertest.NewEnv(t)
			cfg := config(t, env)
			cfg.Heartbeats = &fakeHeartbeats{err: tt.err}
			addr := startServer(t, cfg)

			conn := servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))
			_, err := statusv1.NewStatusServiceClient(conn).Heartbeat(t.Context(), statusv1.HeartbeatRequest_builder{}.Build())

			st, ok := status.FromError(err)
			require.True(t, ok, "expected a gRPC status error, got: %v", err)
			require.Equal(t, tt.wantCode, st.Code())
			require.Equal(t, tt.wantMessage, st.Message())
			require.NotContains(t, st.Message(), "10.0.0.5")
		})
	}
}

func TestHeartbeatWithoutASiteTenantFailsClosed(t *testing.T) {
	t.Parallel()

	// The server's policy always sets a site tenant, so this calls the
	// handler directly, as a broken policy would let a request reach it.
	_, err := (&api.StatusService{}).Heartbeat(t.Context(), statusv1.HeartbeatRequest_builder{}.Build())

	st, ok := status.FromError(err)
	require.True(t, ok, "expected a gRPC status error, got: %v", err)
	require.Equal(t, codes.Internal, st.Code())
	require.Equal(t, "internal error", st.Message())
}

// The Server's interceptors (validation, recovery, mTLS) are tested in
// server_test.go. These tests cover the status handler itself.

func TestServerLogsHeartbeats(t *testing.T) {
	t.Parallel()

	var (
		mu    sync.Mutex
		lines []string
	)
	env := servertest.NewEnv(t)
	cfg := config(t, env)
	cfg.Logger = funcr.New(func(prefix, args string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, prefix+" "+args)
	}, funcr.Options{})
	addr := startServer(t, cfg)

	conn := servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t)))
	resp, err := statusv1.NewStatusServiceClient(conn).Heartbeat(t.Context(),
		statusv1.HeartbeatRequest_builder{OperatorVersion: new("v1.2.3")}.Build())
	require.NoError(t, err)
	require.NotNil(t, resp)

	mu.Lock()
	defer mu.Unlock()
	var heartbeats []string
	for _, l := range lines {
		if strings.Contains(l, `"msg"="heartbeat"`) {
			heartbeats = append(heartbeats, l)
		}
	}
	require.Len(t, heartbeats, 1, "log lines: %v", lines)
	require.Contains(t, heartbeats[0], `"account"="acmeco"`)
	require.Contains(t, heartbeats[0], `"site"="acme"`)
	require.Contains(t, heartbeats[0], `"operatorVersion"="v1.2.3"`)
}

func TestHeartbeatHealth(t *testing.T) {
	t.Parallel()

	check := func(name string, state statusv1.HealthState, reason string) *statusv1.SiteHealth_Check {
		return statusv1.SiteHealth_Check_builder{Name: new(name), State: state.Enum(), Reason: new(reason)}.Build()
	}
	health := func(age time.Duration, checks ...*statusv1.SiteHealth_Check) *statusv1.SiteHealth {
		return statusv1.SiteHealth_builder{Age: durationpb.New(age), Checks: checks}.Build()
	}

	tests := []struct {
		name     string
		health   *statusv1.SiteHealth
		want     *sitewf.Health
		wantCode codes.Code
	}{
		{name: "a heartbeat without health passes no health on"},
		{
			name: "a heartbeat's health is passed on",
			health: health(20*time.Second,
				check("frontend", statusv1.HealthState_HEALTH_STATE_HEALTHY, "frontend is answering"),
				check("persistence", statusv1.HealthState_HEALTH_STATE_DEGRADED, "persistence is slow"),
				check("shards", statusv1.HealthState_HEALTH_STATE_UNHEALTHY, "every shard moved recently"),
				check("backlog", statusv1.HealthState_HEALTH_STATE_UNKNOWN, "no metrics for this cluster")),
			want: &sitewf.Health{Age: 20 * time.Second, Checks: []sitehealth.Check{
				{Name: "frontend", State: sitehealth.Healthy, Reason: "frontend is answering"},
				{Name: "persistence", State: sitehealth.Degraded, Reason: "persistence is slow"},
				{Name: "shards", State: sitehealth.Unhealthy, Reason: "every shard moved recently"},
				{Name: "backlog", State: sitehealth.Unknown, Reason: "no metrics for this cluster"},
			}},
		},
		{
			name: "the monitor check next to another is refused",
			health: health(0, check("monitor", statusv1.HealthState_HEALTH_STATE_UNKNOWN, "monitor stale"),
				check("frontend", statusv1.HealthState_HEALTH_STATE_HEALTHY, "")),
			wantCode: codes.InvalidArgument,
		},
		{
			name: "two checks with the same name are refused",
			health: health(0, check("frontend", statusv1.HealthState_HEALTH_STATE_HEALTHY, ""),
				check("frontend", statusv1.HealthState_HEALTH_STATE_UNHEALTHY, "")),
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "a reason with a NUL is refused",
			health:   health(0, check("frontend", statusv1.HealthState_HEALTH_STATE_DEGRADED, "a\x00b")),
			wantCode: codes.InvalidArgument,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := servertest.NewEnv(t)
			fake := &fakeHeartbeats{}
			cfg := config(t, env)
			cfg.Heartbeats = fake
			addr := startServer(t, cfg)
			site := env.Issuing.IssueSite(t, "acmeco", "gcp-1")

			conn := servertest.Dial(t, addr, env.ClientTLS(&site))
			_, err := statusv1.NewStatusServiceClient(conn).Heartbeat(t.Context(), statusv1.HeartbeatRequest_builder{
				Health: tt.health,
			}.Build())

			fake.mu.Lock()
			defer fake.mu.Unlock()
			if tt.wantCode != codes.OK {
				require.Equal(t, tt.wantCode, status.Code(err))
				require.Contains(t, status.Convert(err).Message(), "invalid site health")
				require.Zero(t, fake.calls, "an invalid health must not reach the site workflow")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, fake.hb.Health)
		})
	}
}

func TestHealthStatesMapToSitehealth(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	fake := &fakeHeartbeats{}
	cfg := config(t, env)
	cfg.Heartbeats = fake
	addr := startServer(t, cfg)
	site := env.Issuing.IssueSite(t, "acmeco", "gcp-1")
	client := statusv1.NewStatusServiceClient(servertest.Dial(t, addr, env.ClientTLS(&site)))

	got := map[sitehealth.State]bool{}
	for value, name := range statusv1.HealthState_name {
		if name == "HEALTH_STATE_UNSPECIFIED" {
			continue
		}
		_, err := client.Heartbeat(t.Context(), statusv1.HeartbeatRequest_builder{
			Health: statusv1.SiteHealth_builder{
				Age: durationpb.New(0),
				Checks: []*statusv1.SiteHealth_Check{statusv1.SiteHealth_Check_builder{
					Name: new("frontend"), State: statusv1.HealthState(value).Enum(),
				}.Build()},
			}.Build(),
		}.Build())
		require.NoError(t, err, name)

		fake.mu.Lock()
		got[fake.hb.Health.Checks[0].State] = true
		fake.mu.Unlock()
	}

	want := map[sitehealth.State]bool{}
	for _, s := range sitehealth.States() {
		want[s] = true
	}
	require.Equal(t, want, got)
}
