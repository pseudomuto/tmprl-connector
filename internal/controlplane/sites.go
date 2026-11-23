// Package controlplane implements the gRPC control plane: the server (see Server) and the services it hosts.
//
// The service definitions live in controlplane/ as protobuf; this package provides the server implementations.
package controlplane

import (
	"context"

	"github.com/pseudomuto/tmprl-connector/controlplane/sites/v1"
)

// SitesService implements the sites.v1.SitesService gRPC API.
//
// It embeds UnimplementedSitesServiceServer (by value, as gRPC requires) so RPCs added to the proto later return
// codes.Unimplemented until they're implemented here, instead of breaking the build.
//
// Requests are validated by the Server's protovalidate interceptor before they reach these methods, so handlers can
// assume their input satisfies the rules in the proto.
type SitesService struct {
	sites.UnimplementedSitesServiceServer
}

// Register registers a site with the control plane.
//
// It's currently a stub that returns an empty response.
func (s *SitesService) Register(ctx context.Context, r *sites.RegisterRequest) (*sites.RegisterResponse, error) {
	return &sites.RegisterResponse{}, nil
}
