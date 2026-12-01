package client

import (
	"context"
	"errors"

	"buf.build/go/protovalidate"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// ValidationInterceptor validates each request with v before sending it. An
// invalid request fails with InvalidArgument, carrying the violations as
// details exactly as the server's interceptor reports them, and the invoker
// (and so the per-RPC credentials) is never called.
func ValidationInterceptor(v protovalidate.Validator) grpc.UnaryClientInterceptor {
	return func(
		ctx context.Context,
		method string,
		req, reply any,
		cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker,
		opts ...grpc.CallOption,
	) error {
		if err := validate(v, req); err != nil {
			return err
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

func validate(v protovalidate.Validator, req any) error {
	msg, ok := req.(proto.Message)
	if !ok {
		return status.Errorf(codes.Internal, "unsupported message type: %T", req)
	}

	err := v.Validate(msg)
	if err == nil {
		return nil
	}

	if valErr, ok := errors.AsType[*protovalidate.ValidationError](err); ok {
		st := status.New(codes.InvalidArgument, err.Error())
		// If the details can't be attached, send the plain InvalidArgument
		// rather than fail differently. Deliberate parity with the server's
		// interceptor, so a request fails the same way on either side.
		if withDetails, detErr := st.WithDetails(valErr.ToProto()); detErr == nil {
			st = withDetails
		}
		return st.Err()
	}

	// The rules themselves are broken (e.g. a CEL expression doesn't
	// compile); fail rather than send an unchecked request.
	return status.Errorf(codes.Internal, "validating request: %v", err)
}
