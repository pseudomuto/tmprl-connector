package client

import (
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Describe formats an RPC error as "<Code>: <message>". For failures the user
// can act on (Unauthenticated, PermissionDenied, Unavailable) it adds a hint
// on a new line.
func Describe(err error) string {
	st := status.Convert(err)
	out := st.Code().String() + ": " + st.Message()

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
