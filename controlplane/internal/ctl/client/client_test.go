package client_test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/client"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

type fakeSites struct {
	sites.UnimplementedSitesServiceServer

	calls atomic.Int32
	auth  atomic.Value
}

func (f *fakeSites) CreateSite(ctx context.Context, req *sites.CreateSiteRequest) (*sites.CreateSiteResponse, error) {
	f.calls.Add(1)
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get("authorization"); len(v) > 0 {
		f.auth.Store(v[0])
	}
	return sites.CreateSiteResponse_builder{}.Build(), nil
}

type countingCreds struct{ calls atomic.Int32 }

func (c *countingCreds) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	c.calls.Add(1)
	return map[string]string{"authorization": "Bearer tok"}, nil
}

func (c *countingCreds) RequireTransportSecurity() bool { return true }

var _ credentials.PerRPCCredentials = (*countingCreds)(nil)

func startServer(t *testing.T) (*fakeSites, string, string) {
	t.Helper()

	root := identitytest.NewRoot(t, "root")
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	identitytest.WriteCAs(t, caFile, root)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	cert := root.IssueServer(t)
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
	})))
	fake := &fakeSites{}
	sites.RegisterSitesServiceServer(srv, fake)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	return fake, lis.Addr().String(), caFile
}

func TestClient(t *testing.T) {
	t.Parallel()

	t.Run("an invalid request fails locally without a token", func(t *testing.T) {
		t.Parallel()

		fake, addr, caFile := startServer(t)
		creds := &countingCreds{}
		conn, err := client.Dial(addr, caFile, creds)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })

		_, err = sites.NewSitesServiceClient(conn).CreateSite(t.Context(),
			sites.CreateSiteRequest_builder{Id: new("Bad_ID")}.Build())

		require.Equal(t, codes.InvalidArgument, status.Code(err))
		require.NotEmpty(t, status.Convert(err).Details())
		require.Zero(t, fake.calls.Load())
		require.Zero(t, creds.calls.Load())
	})

	t.Run("a valid request carries the token", func(t *testing.T) {
		t.Parallel()

		fake, addr, caFile := startServer(t)
		creds := &countingCreds{}
		conn, err := client.Dial(addr, caFile, creds)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })

		_, err = sites.NewSitesServiceClient(conn).CreateSite(t.Context(),
			sites.CreateSiteRequest_builder{Id: new("good-id")}.Build())

		require.NoError(t, err)
		require.Equal(t, "Bearer tok", fake.auth.Load())
		require.EqualValues(t, 1, fake.calls.Load())
	})
}

func TestDial(t *testing.T) {
	t.Parallel()

	t.Run("a missing CA file is an error", func(t *testing.T) {
		t.Parallel()

		_, err := client.Dial("127.0.0.1:1", filepath.Join(t.TempDir(), "nope.pem"), &countingCreds{})
		require.ErrorContains(t, err, "reading CA file")
	})

	t.Run("a CA file with no PEM certificates is an error", func(t *testing.T) {
		t.Parallel()

		caFile := filepath.Join(t.TempDir(), "ca.pem")
		require.NoError(t, os.WriteFile(caFile, []byte("not pem"), 0o600))

		_, err := client.Dial("127.0.0.1:1", caFile, &countingCreds{})
		require.ErrorContains(t, err, "no PEM certificates")
	})

	t.Run("nil credentials are an error", func(t *testing.T) {
		t.Parallel()

		_, err := client.Dial("127.0.0.1:1", "", nil)
		require.ErrorContains(t, err, "credentials")
	})
}

// brokenValidator fails with an error that isn't a validation error, like a
// rule that doesn't compile.
type brokenValidator struct{}

func (brokenValidator) Validate(proto.Message, ...protovalidate.ValidationOption) error {
	return errors.New("compiling rules: bad CEL")
}

func TestValidationInterceptor(t *testing.T) {
	t.Parallel()

	t.Run("a broken validator fails with Internal and never invokes", func(t *testing.T) {
		t.Parallel()

		invoked := false
		err := client.ValidationInterceptor(brokenValidator{})(
			t.Context(), "/sites.v1.SitesService/CreateSite",
			sites.CreateSiteRequest_builder{Id: new("good-id")}.Build(), nil, nil,
			func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
				invoked = true
				return nil
			},
		)

		require.Equal(t, codes.Internal, status.Code(err))
		require.ErrorContains(t, err, "bad CEL")
		require.False(t, invoked)
	})
}

func TestDescribe(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want string
	}{
		{"adds a login hint to Unauthenticated", status.Error(codes.Unauthenticated, "bad token"),
			"Unauthenticated: bad token\nyour login was rejected; run ctl login again"},
		{"adds an admin hint to PermissionDenied", status.Error(codes.PermissionDenied, "nope"),
			"PermissionDenied: nope\nthis needs an account admin"},
		{"adds a network hint to Unavailable", status.Error(codes.Unavailable, "down"),
			"Unavailable: down\ncan't reach the control plane; check the context's URL and your network"},
		{"adds nothing for other codes", status.Error(codes.NotFound, "no site"), "NotFound: no site"},
		{"keeps a wrapped error's context before the code",
			fmt.Errorf("creating site %q: %w", "x", status.Error(codes.PermissionDenied, "admin role required")),
			"creating site \"x\": PermissionDenied: admin role required\nthis needs an account admin"},
		{"keeps every layer of context",
			fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", status.Error(codes.NotFound, "no site"))),
			"outer: inner: NotFound: no site"},
		{"keeps the whole message when the status isn't at its end",
			fmt.Errorf("%w (after 3 tries)", status.Error(codes.Unavailable, "down")),
			"Unavailable: rpc error: code = Unavailable desc = down (after 3 tries)\n" +
				"can't reach the control plane; check the context's URL and your network"},
		{"prefers a hint the caller chose over the default",
			client.WithHint(status.Error(codes.PermissionDenied, "nope"), "this needs a global admin"),
			"PermissionDenied: nope\nthis needs a global admin"},
		{"prefers a chosen hint on a wrapped error and keeps the context",
			fmt.Errorf("listing: %w", client.WithHint(status.Error(codes.Unauthenticated, "bad"), "check roles")),
			"listing: Unauthenticated: bad\ncheck roles"},
		{"prefers a chosen hint under outer context",
			client.WithHint(fmt.Errorf("listing: %w", status.Error(codes.PermissionDenied, "nope")), "ask"),
			"listing: PermissionDenied: nope\nask"},
		{"prints an error that isn't an RPC error as is", errors.New("reading spec: no such file"),
			"reading spec: no such file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, client.Describe(tt.err))
		})
	}
}

func TestWithHint(t *testing.T) {
	t.Parallel()

	t.Run("keeps the status error reachable", func(t *testing.T) {
		t.Parallel()
		err := client.WithHint(status.Error(codes.PermissionDenied, "nope"), "hint")
		require.Equal(t, codes.PermissionDenied, status.Code(err))
		require.EqualError(t, err, "rpc error: code = PermissionDenied desc = nope")
	})

	t.Run("passes nil through", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, client.WithHint(nil, "hint"))
	})
}
