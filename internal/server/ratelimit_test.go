package server_test

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/internal/server"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

// slowRefill is a rate so low that no token comes back during a test.
const slowRefill = 0.0001

func TestRateLimitThroughAServer(t *testing.T) {
	t.Parallel()

	check := func(t *testing.T, conn healthpb.HealthClient) error {
		t.Helper()
		_, err := conn.Check(t.Context(), &healthpb.HealthCheckRequest{})
		return err
	}

	t.Run("a site past its burst is told to slow down while another site is unaffected", func(t *testing.T) {
		t.Parallel()

		env := servertest.NewEnv(t)
		plane := mtlsPlane(t, env, "")
		plane.RateLimit = &server.RateLimit{PerSecond: slowRefill, Burst: 3}
		srv, err := server.New(env.Config(t), plane)
		require.NoError(t, err)
		addr := servertest.Start(t, srv)

		noisy := healthpb.NewHealthClient(servertest.Dial(t, addr,
			env.ClientTLS(new(env.Issuing.IssueSite(t, "acmeco", "noisy")))))
		quiet := healthpb.NewHealthClient(servertest.Dial(t, addr,
			env.ClientTLS(new(env.Issuing.IssueSite(t, "acmeco", "quiet")))))

		for range 3 {
			require.NoError(t, check(t, noisy))
		}
		err = check(t, noisy)
		require.Equal(t, codes.ResourceExhausted, status.Code(err), "error: %v", err)
		require.Equal(t, "too many requests, slow down", status.Convert(err).Message())

		require.NoError(t, check(t, quiet), "another site has its own bucket")
	})

	t.Run("sites in different accounts with the same ID have separate buckets", func(t *testing.T) {
		t.Parallel()

		env := servertest.NewEnv(t)
		plane := mtlsPlane(t, env, "")
		plane.RateLimit = &server.RateLimit{PerSecond: slowRefill, Burst: 1}
		srv, err := server.New(env.Config(t), plane)
		require.NoError(t, err)
		addr := servertest.Start(t, srv)

		a := healthpb.NewHealthClient(servertest.Dial(t, addr,
			env.ClientTLS(new(env.Issuing.IssueSite(t, "acmeco", "site")))))
		b := healthpb.NewHealthClient(servertest.Dial(t, addr,
			env.ClientTLS(new(env.Issuing.IssueSite(t, "otherco", "site")))))

		require.NoError(t, check(t, a))
		require.Equal(t, codes.ResourceExhausted, status.Code(check(t, a)))
		require.NoError(t, check(t, b))
	})

	t.Run("a rate of zero disables limiting", func(t *testing.T) {
		t.Parallel()

		env := servertest.NewEnv(t)
		plane := mtlsPlane(t, env, "")
		plane.RateLimit = &server.RateLimit{}
		srv, err := server.New(env.Config(t), plane)
		require.NoError(t, err)
		addr := servertest.Start(t, srv)

		client := healthpb.NewHealthClient(servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t))))
		for range 50 {
			require.NoError(t, check(t, client))
		}
	})

	t.Run("a plane without a limit is unlimited", func(t *testing.T) {
		t.Parallel()

		env := servertest.NewEnv(t)
		srv, err := server.New(env.Config(t), mtlsPlane(t, env, ""))
		require.NoError(t, err)
		addr := servertest.Start(t, srv)

		client := healthpb.NewHealthClient(servertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t))))
		for range 50 {
			require.NoError(t, check(t, client))
		}
	})
}

func TestNewRejectsInvalidRateLimits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		limit server.RateLimit
	}{
		{name: "a negative rate is rejected", limit: server.RateLimit{PerSecond: -1, Burst: 5}},
		{name: "a rate without a burst is rejected", limit: server.RateLimit{PerSecond: 1}},
		{name: "a NaN rate is rejected", limit: server.RateLimit{PerSecond: math.NaN(), Burst: 5}},
		{name: "an infinite rate is rejected", limit: server.RateLimit{PerSecond: math.Inf(1), Burst: 5}},
		{name: "a negative infinite rate is rejected", limit: server.RateLimit{PerSecond: math.Inf(-1), Burst: 5}},
	}

	env := servertest.NewEnv(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			plane := mtlsPlane(t, env, "")
			plane.RateLimit = &tt.limit
			_, err := server.New(env.Config(t), plane)
			require.ErrorContains(t, err, "rate limit")
		})
	}
}

func TestSiteLimiterDropsIdleSites(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := server.NewSiteLimiter(server.RateLimit{PerSecond: slowRefill, Burst: 1}, func() time.Time { return now })

	require.True(t, l.Allow("acmeco", "idle"))
	require.False(t, l.Allow("acmeco", "idle"), "the bucket is empty")
	require.True(t, l.Allow("acmeco", "busy"))
	require.Equal(t, 2, l.Len())

	now = now.Add(9 * time.Minute)
	require.False(t, l.Allow("acmeco", "busy"))
	require.Equal(t, 2, l.Len(), "nothing has been idle for 10 minutes yet")

	now = now.Add(2 * time.Minute)
	require.False(t, l.Allow("acmeco", "busy"), "a busy site keeps its bucket")
	require.Equal(t, 1, l.Len(), "the site idle for 11 minutes is dropped")

	require.True(t, l.Allow("acmeco", "idle"), "a dropped site starts with a full bucket")
}
