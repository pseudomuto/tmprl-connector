package sitedetails_test

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/pseudomuto/tmprl-connector/tasks/internal/sitedetails"
)

// describeClusterMethod is the server's full method name, which the mirror
// must match for the call to reach it.
const describeClusterMethod = "/temporal.server.api.adminservice.v1.AdminService/DescribeCluster"

func TestNodeCounter(t *testing.T) {
	t.Parallel()

	t.Run("counts decode from the server's wire format without addresses", func(t *testing.T) {
		t.Parallel()

		counts, err := sitedetails.NewNodeCounter(
			adminServer(t, describeClusterResponse(t)),
		).NodeCounts(t.Context())
		require.NoError(t, err)
		require.Equal(t, map[string]int{"frontend": 2, "history": 1}, counts)
	})

	t.Run("the server's status is returned as is", func(t *testing.T) {
		t.Parallel()

		_, err := sitedetails.NewNodeCounter(adminServer(t, nil)).NodeCounts(t.Context())
		require.Equal(t, codes.PermissionDenied, status.Code(err))
	})
}

// adminServer serves DescribeCluster over bufconn, answering with resp
// verbatim (or PermissionDenied when resp is nil). It's built without the
// mirror's types, so the test proves the mirror talks to the real method
// path and decodes the real wire format.
func adminServer(t *testing.T, resp []byte) *grpc.ClientConn {
	t.Helper()

	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
		method, _ := grpc.MethodFromServerStream(stream)
		if method != describeClusterMethod {
			return status.Errorf(codes.Unimplemented, "unknown method %s", method)
		}
		if err := stream.RecvMsg(&emptypb.Empty{}); err != nil {
			return err
		}
		if resp == nil {
			return status.Error(codes.PermissionDenied, "admin calls are denied")
		}
		msg := &emptypb.Empty{}
		msg.ProtoReflect().SetUnknown(resp)
		return stream.SendMsg(msg)
	}))
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// describeClusterResponse encodes a DescribeClusterResponse with the field
// numbers of temporal.server.api.adminservice.v1 at v1.32.2, including every
// address-bearing field the mirror leaves out.
func describeClusterResponse(t *testing.T) []byte {
	t.Helper()

	host := func(identity string) []byte {
		return protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), identity)
	}
	ring := func(role string, members ...string) []byte {
		var b []byte
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, role)
		b = protowire.AppendTag(b, 2, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(len(members)))
		for _, m := range members {
			b = protowire.AppendTag(b, 3, protowire.BytesType)
			b = protowire.AppendBytes(b, host(m))
		}
		return b
	}

	var info []byte
	info = protowire.AppendTag(info, 1, protowire.BytesType)
	info = protowire.AppendBytes(info, host("10.0.0.1:7233"))
	for _, m := range []string{"10.0.0.1:7233", "10.0.0.2:7233", "10.0.0.3:7234"} {
		info = protowire.AppendTag(info, 2, protowire.BytesType)
		info = protowire.AppendString(info, m)
	}
	info = protowire.AppendTag(info, 3, protowire.BytesType)
	info = protowire.AppendBytes(info, ring("frontend", "10.0.0.1:7233", "10.0.0.2:7233"))
	info = protowire.AppendTag(info, 3, protowire.BytesType)
	info = protowire.AppendBytes(info, ring("history", "10.0.0.3:7234"))

	var resp []byte
	// server_version = 2, a field the mirror doesn't declare.
	resp = protowire.AppendTag(resp, 2, protowire.BytesType)
	resp = protowire.AppendString(resp, "1.32.2")
	resp = protowire.AppendTag(resp, 3, protowire.BytesType)
	resp = protowire.AppendBytes(resp, info)
	return resp
}
