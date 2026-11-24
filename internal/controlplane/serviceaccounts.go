package controlplane

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/pseudomuto/tmprl-connector/controlplane/serviceaccounts/v1"
	"github.com/pseudomuto/tmprl-connector/internal/apiserver"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// ServiceAccountsService implements the serviceaccounts.v1.ServiceAccountsService
// gRPC API: it issues and renews service account certificates.
//
// The Server only registers it when an issuing CA is configured, and enforces
// who may call each RPC before the handler runs (account admins for
// IssueCertificate, service accounts for RenewCertificate). Both RPCs act on
// the caller's own account, taken from its tenant, never from the request.
//
// Requests are validated by the Server's protovalidate interceptor before
// they reach these methods.
type ServiceAccountsService struct {
	serviceaccounts.UnimplementedServiceAccountsServiceServer

	signer *apiserver.CertificateSigner
}

// IssueCertificate signs a certificate for the named service account in the
// caller's account.
func (s *ServiceAccountsService) IssueCertificate(
	ctx context.Context,
	req *serviceaccounts.IssueCertificateRequest,
) (*serviceaccounts.IssueCertificateResponse, error) {
	cert, err := s.issue(ctx, req.GetName(), req.GetCsr())
	if err != nil {
		return nil, err
	}

	return &serviceaccounts.IssueCertificateResponse{Certificate: cert}, nil
}

// RenewCertificate signs a new certificate for the calling service account,
// with the same account and name.
func (s *ServiceAccountsService) RenewCertificate(
	ctx context.Context,
	req *serviceaccounts.RenewCertificateRequest,
) (*serviceaccounts.RenewCertificateResponse, error) {
	t, ok := identity.TenantFromContext(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "no authenticated tenant")
	}

	cert, err := s.issue(ctx, t.Principal.Name, req.GetCsr())
	if err != nil {
		return nil, err
	}

	return &serviceaccounts.RenewCertificateResponse{Certificate: cert}, nil
}

// issue signs a certificate for name in the caller's account (see
// apiserver.CertificateSigner) and converts it to the API's message.
func (s *ServiceAccountsService) issue(ctx context.Context, name string, csr []byte) (*serviceaccounts.Certificate, error) {
	issued, err := s.signer.Sign(ctx, name, csr)
	if err != nil {
		return nil, err
	}
	return &serviceaccounts.Certificate{Chain: issued.ChainPEM, NotAfter: timestamppb.New(issued.NotAfter)}, nil
}
