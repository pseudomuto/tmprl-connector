package api

import (
	"context"
	"errors"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/server"
)

// SitesService implements the sites.v1.SitesService gRPC API: account admins
// manage their account's sites and issue each site's first certificate.
// Sites renew their own through the data plane.
//
// The server only registers it when an issuing CA is configured, and only
// lets account admins call it. Every RPC acts on the caller's own account,
// taken from its tenant, never from the request, so another account's site
// is NOT_FOUND.
//
// Requests are validated by the server's protovalidate interceptor before
// they reach these methods.
//
// Errors are gRPC status errors: NotFound for an unknown site,
// AlreadyExists for a taken ID, FailedPrecondition for a deleted account,
// the signer's own status errors from IssueCertificate, and Internal
// (logged, with the cause kept out of the response) otherwise.
type SitesService struct {
	sites.UnimplementedSitesServiceServer

	store  *store.Store
	signer *server.CertificateSigner
	logger logr.Logger
}

// CreateSite creates a site in the caller's account and returns it.
func (s *SitesService) CreateSite(ctx context.Context, req *sites.CreateSiteRequest) (*sites.CreateSiteResponse, error) {
	site, err := s.store.CreateSite(ctx, accountID(ctx), req.GetId(), req.GetDescription())
	if err != nil {
		return nil, s.error(err, "creating site", req.GetId())
	}

	return sites.CreateSiteResponse_builder{Site: siteProto(site)}.Build(), nil
}

// DeleteSite deletes a site of the caller's account and returns it. It
// doesn't revoke the site's certificates.
func (s *SitesService) DeleteSite(ctx context.Context, req *sites.DeleteSiteRequest) (*sites.DeleteSiteResponse, error) {
	site, err := s.store.DeleteSite(ctx, accountID(ctx), req.GetId())
	if err != nil {
		return nil, s.error(err, "deleting site", req.GetId())
	}

	return sites.DeleteSiteResponse_builder{Site: siteProto(site)}.Build(), nil
}

// GetSite returns one site of the caller's account.
func (s *SitesService) GetSite(ctx context.Context, req *sites.GetSiteRequest) (*sites.GetSiteResponse, error) {
	site, err := s.store.GetSite(ctx, accountID(ctx), req.GetId())
	if err != nil {
		return nil, s.error(err, "getting site", req.GetId())
	}

	return sites.GetSiteResponse_builder{Site: siteProto(site)}.Build(), nil
}

// IssueCertificate signs a certificate for a site of the caller's account.
// The site must exist; the signer then checks the denylist and sets the
// identity itself.
func (s *SitesService) IssueCertificate(
	ctx context.Context,
	req *sites.IssueCertificateRequest,
) (*sites.IssueCertificateResponse, error) {
	if _, err := s.store.GetSite(ctx, accountID(ctx), req.GetSiteId()); err != nil {
		return nil, s.error(err, "issuing certificate", req.GetSiteId())
	}

	issued, err := s.signer.Sign(ctx, req.GetSiteId(), req.GetCsr())
	if err != nil {
		return nil, err
	}

	return sites.IssueCertificateResponse_builder{
		Certificate: sites.Certificate_builder{
			Chain:    issued.ChainPEM,
			NotAfter: timestamppb.New(issued.NotAfter),
		}.Build(),
	}.Build(), nil
}

// ListSites returns the caller's account's sites, sorted by ID.
func (s *SitesService) ListSites(ctx context.Context, _ *sites.ListSitesRequest) (*sites.ListSitesResponse, error) {
	list, err := s.store.ListSites(ctx, accountID(ctx))
	if err != nil {
		return nil, s.error(err, "listing sites", "")
	}

	out := make([]*sites.Site, 0, len(list))
	for _, site := range list {
		out = append(out, siteProto(site))
	}

	return sites.ListSitesResponse_builder{Sites: out}.Build(), nil
}

// UpdateSite changes a site's description and returns the site.
func (s *SitesService) UpdateSite(ctx context.Context, req *sites.UpdateSiteRequest) (*sites.UpdateSiteResponse, error) {
	site, err := s.store.UpdateSiteDescription(ctx, accountID(ctx), req.GetId(), req.GetDescription())
	if err != nil {
		return nil, s.error(err, "updating site", req.GetId())
	}

	return sites.UpdateSiteResponse_builder{Site: siteProto(site)}.Build(), nil
}

// error converts a store error from doing what to siteID into a status
// error, logging anything unexpected.
func (s *SitesService) error(err error, what, siteID string) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return status.Errorf(codes.NotFound, "site %q not found", siteID)
	case errors.Is(err, store.ErrAlreadyExists):
		return status.Errorf(codes.AlreadyExists, "site %q already exists", siteID)
	case errors.Is(err, store.ErrAccountDeleted):
		return status.Error(codes.FailedPrecondition, "account is deleted")
	default:
		s.logger.Error(err, what, "site", siteID)
		return status.Error(codes.Internal, what+" failed")
	}
}

// accountID returns the caller's account. The policy requires one before any
// handler runs, so it's never empty here.
func accountID(ctx context.Context) string {
	t, _ := identity.TenantFromContext(ctx)
	return t.AccountID
}

// siteProto converts a stored site to its API form.
func siteProto(s *store.Site) *sites.Site {
	return sites.Site_builder{
		Id:          new(s.ID),
		Description: new(s.Description),
		CreatedAt:   timestamppb.New(s.CreatedAt),
		UpdatedAt:   timestamppb.New(s.UpdatedAt),
	}.Build()
}
