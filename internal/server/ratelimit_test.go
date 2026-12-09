package server_test

import (
	"context"
	"crypto/tls"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

const (
	// slowRefill is a rate so low that no token comes back during a test.
	slowRefill = 0.0001

	// assertionAudience is the audience the assertion tests' plane accepts.
	assertionAudience = "https://dataplane.example.com"

	// probeService is a service with one method policy denies and one it
	// allows.
	probeService = "test.v1.ProbeService"
)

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

	t.Run("a call denied by policy spends no token", func(t *testing.T) {
		t.Parallel()

		env := servertest.NewEnv(t)
		plane := mtlsPlane(t, env, "")
		plane.Policy.MethodRules = map[string]map[string]func(context.Context) error{
			probeService: {
				"/" + probeService + "/Denied": func(context.Context) error {
					return status.Error(codes.PermissionDenied, "denied for the test")
				},
				"/" + probeService + "/Allowed": func(context.Context) error { return nil },
			},
		}
		plane.Register = registerProbe
		plane.RateLimit = &server.RateLimit{PerSecond: slowRefill, Burst: 1}
		srv, err := server.New(env.Config(t), plane)
		require.NoError(t, err)
		addr := servertest.Start(t, srv)

		conn := servertest.Dial(t, addr, env.ClientTLS(new(env.Issuing.IssueSite(t, "acmeco", "site"))))
		call := func(method string) error {
			return conn.Invoke(t.Context(), "/"+probeService+"/"+method, &emptypb.Empty{}, &emptypb.Empty{})
		}
		for range 3 {
			err := call("Denied")
			require.Equal(t, codes.PermissionDenied, status.Code(err), "error: %v", err)
		}

		require.NoError(t, call("Allowed"), "the denied calls left the token")
		require.Equal(t, codes.ResourceExhausted, status.Code(call("Allowed")), "the allowed call spent it")
	})

	// The interceptor order is pinned by the denied-by-policy subtest above,
	// since a caller without a verified identity never has a bucket.
	t.Run("a rejected request spends no token", func(t *testing.T) {
		t.Parallel()

		env := servertest.NewEnv(t)
		plane := assertionPlane(t, env)
		plane.RateLimit = &server.RateLimit{PerSecond: slowRefill, Burst: 1}
		srv, err := server.New(env.Config(t), plane)
		require.NoError(t, err)
		addr := servertest.Start(t, srv)

		cert := env.Issuing.IssueSite(t, "acmeco", "site")
		client := healthpb.NewHealthClient(servertest.Dial(t, addr, env.ClientTLS(&cert)))

		// A client certificate together with a bearer token is rejected.
		ctx := bearer(t, identitytest.SignAssertion(t, cert, assertionAudience, nil, nil))
		for range 3 {
			_, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
			require.Equal(t, codes.Unauthenticated, status.Code(err), "error: %v", err)
		}

		require.NoError(t, check(t, client), "the rejected calls left the token")
	})

	t.Run("an assertion is limited under the same key as mTLS", func(t *testing.T) {
		t.Parallel()

		env := servertest.NewEnv(t)
		plane := assertionPlane(t, env)
		plane.RateLimit = &server.RateLimit{PerSecond: slowRefill, Burst: 1}
		srv, err := server.New(env.Config(t), plane)
		require.NoError(t, err)
		addr := servertest.Start(t, srv)

		cert := env.Issuing.IssueSite(t, "acmeco", "site")
		overMTLS := healthpb.NewHealthClient(servertest.Dial(t, addr, env.ClientTLS(&cert)))
		overAssertion := healthpb.NewHealthClient(servertest.Dial(t, addr, env.ClientTLS(nil)))
		ctx := bearer(t, identitytest.SignAssertion(t, cert, assertionAudience, nil, nil))

		require.NoError(t, check(t, overMTLS))

		_, err = overAssertion.Check(ctx, &healthpb.HealthCheckRequest{})
		require.Equal(t, codes.ResourceExhausted, status.Code(err), "error: %v", err)

		other := env.Issuing.IssueSite(t, "acmeco", "other")
		ctx = bearer(t, identitytest.SignAssertion(t, other, assertionAudience, nil, nil))
		_, err = overAssertion.Check(ctx, &healthpb.HealthCheckRequest{})
		require.NoError(t, err, "another site has its own bucket")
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

func TestSiteLimiterIsSafeUnderConcurrentUseAndSweeps(t *testing.T) {
	t.Parallel()

	var clock atomic.Int64
	clock.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	l := server.NewSiteLimiter(server.RateLimit{PerSecond: slowRefill, Burst: 5}, func() time.Time {
		return time.Unix(0, clock.Load()).UTC()
	})

	sites := []string{"a", "b", "c"}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for range 500 {
				l.Allow("acmeco", sites[i%len(sites)])
				l.Len()
			}
		})
	}
	// Advance past the idle time over and over, so sweeps run while the
	// callers above are using the buckets.
	wg.Go(func() {
		for range 100 {
			clock.Add(int64(2 * time.Minute * 6))
		}
	})
	wg.Wait()

	require.LessOrEqual(t, l.Len(), len(sites))

	clock.Add(int64(time.Hour))
	require.True(t, l.Allow("acmeco", "a"), "a site that was dropped starts full")
	require.Equal(t, 1, l.Len(), "every other site was idle long enough to be dropped")
}

// assertionPlane is mtlsPlane that also takes site assertions for
// assertionAudience from clients that send no certificate.
func assertionPlane(t *testing.T, env *servertest.Env) server.Plane {
	t.Helper()

	plane := mtlsPlane(t, env, "")
	assertions, err := identity.NewAssertionVerifier(plane.Trust, assertionAudience)
	require.NoError(t, err)
	plane.ClientAuth = tls.VerifyClientCertIfGiven
	plane.Authenticator = identity.NewSiteAuthenticator(assertions, logr.Discard())
	return plane
}

// bearer is a context whose outgoing calls carry token as a bearer token.
func bearer(t *testing.T, token string) context.Context {
	t.Helper()

	return metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+token)
}

// registerProbe hosts probeService, whose methods answer with an empty
// message.
func registerProbe(r grpc.ServiceRegistrar) {
	method := func(name string) grpc.MethodDesc {
		return grpc.MethodDesc{
			MethodName: name,
			Handler: func(
				srv any, ctx context.Context, dec func(any) error, intercept grpc.UnaryServerInterceptor,
			) (any, error) {
				in := new(emptypb.Empty)
				if err := dec(in); err != nil {
					return nil, err
				}

				reply := func(context.Context, any) (any, error) { return &emptypb.Empty{}, nil }
				if intercept == nil {
					return reply(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/" + probeService + "/" + name}
				return intercept(ctx, in, info, reply)
			},
		}
	}
	r.RegisterService(&grpc.ServiceDesc{
		ServiceName: probeService,
		HandlerType: (*any)(nil),
		Methods:     []grpc.MethodDesc{method("Denied"), method("Allowed")},
	}, struct{}{})
}
