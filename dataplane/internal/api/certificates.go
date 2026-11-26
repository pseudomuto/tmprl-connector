package api

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/certificates/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/server"
)

// CertificatesService implements the certificates.v1.CertificatesService gRPC
// API: service accounts renew their own certificates.
//
// The server only registers it when an issuing CA is configured, and only
// service accounts can reach it. Renew keeps the caller's identity, taken
// from its tenant, never from the request.
//
// Requests are validated by the server's protovalidate interceptor before
// they reach these methods.
type CertificatesService struct {
	certificates.UnimplementedCertificatesServiceServer

	signer *server.CertificateSigner
}

// Renew signs a new certificate for the calling service account, with the
// same account and name.
func (s *CertificatesService) Renew(ctx context.Context, req *certificates.RenewRequest) (*certificates.RenewResponse, error) {
	t, ok := identity.TenantFromContext(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "no authenticated tenant")
	}

	issued, err := s.signer.Sign(ctx, t.Principal.Name, req.GetCsr())
	if err != nil {
		return nil, err
	}

	return certificates.RenewResponse_builder{
		Certificate: certificates.Certificate_builder{
			Chain:    issued.ChainPEM,
			NotAfter: timestamppb.New(issued.NotAfter),
		}.Build(),
	}.Build(), nil
}
