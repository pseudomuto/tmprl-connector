// Package controlplane implements the operator's gRPC control plane services.
//
// The service definitions live in controlplane/ as protobuf; this package provides the server implementations.
package controlplane

import (
	"context"
	"errors"

	"buf.build/go/protovalidate"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/pseudomuto/tmprl-connector/controlplane/sites/v1"
)

// SitesService implements the sites.v1.SitesService gRPC API.
//
// It embeds UnimplementedSitesServiceServer (by value, as gRPC requires) so RPCs added to the proto later return
// codes.Unimplemented until they're implemented here, instead of breaking the build.
type SitesService struct {
	sites.UnimplementedSitesServiceServer
}

// Register registers a site with the control plane.
//
// The request is checked against the protovalidate rules in register.proto; violations return
// codes.InvalidArgument. Beyond validation it's currently a stub that returns an empty response.
func (s *SitesService) Register(ctx context.Context, r *sites.RegisterRequest) (*sites.RegisterResponse, error) {
	if err := validate(r); err != nil {
		return nil, err
	}

	return &sites.RegisterResponse{}, nil
}

// validate checks msg against its protovalidate rules and converts failures to gRPC status errors.
//
// Rule violations are the caller's fault: they return InvalidArgument with a buf.validate.Violations detail attached,
// so clients can see exactly which fields failed which rules. Anything else, such as a rule that fails to compile, is
// a server bug (Internal).
//
// TODO: move this into a protovalidate interceptor once there's a gRPC server to install it on.
func validate(msg proto.Message) error {
	err := protovalidate.Validate(msg)
	if err == nil {
		return nil
	}

	if valErr, ok := errors.AsType[*protovalidate.ValidationError](err); ok {
		st, detailErr := status.New(codes.InvalidArgument, valErr.Error()).WithDetails(valErr.ToProto())
		if detailErr != nil {
			return status.Errorf(codes.Internal, "attaching validation details for %T: %v", msg, detailErr)
		}
		return st.Err()
	}

	return status.Errorf(codes.Internal, "validating %T: %v", msg, err)
}
