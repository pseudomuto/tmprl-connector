package controlplane

import (
	"context"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/pseudomuto/tmprl-connector/controlplane/serviceaccounts/v1"
	"github.com/pseudomuto/tmprl-connector/internal/apiserver"
)

// ServiceAccountsService implements the serviceaccounts.v1.ServiceAccountsService
// gRPC API: account admins issue service account certificates. Service
// accounts renew their own through the data plane.
//
// The server only registers it when an issuing CA is configured, and only
// lets account admins call IssueCertificate. It acts on the caller's own
// account, taken from its tenant, never from the request.
//
// Requests are validated by the server's protovalidate interceptor before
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
	issued, err := s.signer.Sign(ctx, req.GetName(), req.GetCsr())
	if err != nil {
		return nil, err
	}

	return &serviceaccounts.IssueCertificateResponse{Certificate: &serviceaccounts.Certificate{
		Chain:    issued.ChainPEM,
		NotAfter: timestamppb.New(issued.NotAfter),
	}}, nil
}
