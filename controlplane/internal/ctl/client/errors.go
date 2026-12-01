package client

import (
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// grpcStatus is what gRPC's status errors implement. status.FromError on a
// wrapped error returns a status whose message is the whole err.Error(),
// which would repeat the code, so Describe finds the status error itself.
type grpcStatus interface {
	error
	GRPCStatus() *status.Status
}

// Describe formats an RPC error as "<Code>: <message>", after the context
// the caller wrapped it with ("creating site "x": PermissionDenied: ..."). For
// failures the user can act on (Unauthenticated, PermissionDenied,
// Unavailable) it adds a hint on a new line. An error that doesn't wrap an
// RPC error is returned as its message.
func Describe(err error) string {
	gs, ok := errors.AsType[grpcStatus](err)
	if !ok {
		return err.Error()
	}

	st := gs.GRPCStatus()
	out := st.Code().String() + ": " + st.Message()
	if prefix, ok := strings.CutSuffix(err.Error(), gs.Error()); ok {
		out = prefix + out
	} else {
		// The status isn't at the end of the message (it was formatted
		// with something after it), so keep the whole message rather than
		// drop any of it.
		out = st.Code().String() + ": " + err.Error()
	}

	switch st.Code() {
	case codes.Unauthenticated:
		out += "\nyour login was rejected; run ctl login again"
	case codes.PermissionDenied:
		out += "\nthis needs an account admin"
	case codes.Unavailable:
		out += "\ncan't reach the control plane; check the context's URL and your network"
	default:
	}

	return out
}
