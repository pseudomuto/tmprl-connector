package api_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	statusv1 "github.com/pseudomuto/tmprl-connector/dataplane/api/status/v1"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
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
}

func (f *fakeHeartbeats) Heartbeat(ctx context.Context, accountID, siteID string,
	hb sitewf.Heartbeat) (*sitewf.HeartbeatResult, error) {
	f.mu.Lock()
	f.calls++
	f.account, f.site, f.hb = accountID, siteID, hb
	f.deadline, f.hasDL = ctx.Deadline()
	block, err := f.block, f.err
	f.mu.Unlock()

	if block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return &sitewf.HeartbeatResult{}, nil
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
