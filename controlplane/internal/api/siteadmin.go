package api

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/siteadmin/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// SiteAdminService implements the siteadmin.v1.SiteAdminService gRPC API,
// which lets global admins read any account's sites and their health. Its
// RPCs act on the account ID in the request, which is why it's a separate
// service from SitesService: the server's policy requires a global admin for
// every RPC here. ListSiteHealth is the one RPC that reads every account.
//
// It embeds UnimplementedSiteAdminServiceServer by value. Errors are gRPC
// status errors: NotFound for an unknown site, InvalidArgument for a bad
// page token, and Internal (logged, with the cause kept out of the
// response) otherwise.
type SiteAdminService struct {
	siteadmin.UnimplementedSiteAdminServiceServer
	siteService
}

// GetSite returns one site of the requested account.
func (s *SiteAdminService) GetSite(
	ctx context.Context,
	req *siteadmin.GetSiteRequest,
) (*siteadmin.GetSiteResponse, error) {
	site, err := s.get(ctx, req.GetAccountId(), req.GetId())
	if err != nil {
		return nil, err
	}

	return siteadmin.GetSiteResponse_builder{Site: site}.Build(), nil
}

// ListSiteHealth returns a page of the sites with monitoring on in every
// active account, ordered by account then site. The state filter and the
// health served are both read as of one instant, so a site that reads as
// "no contact" also filters as UNKNOWN.
func (s *SiteAdminService) ListSiteHealth(
	ctx context.Context,
	req *siteadmin.ListSiteHealthRequest,
) (*siteadmin.ListSiteHealthResponse, error) {
	afterAccount, afterSite, err := decodeSiteHealthListToken(req.GetPageToken())
	if err != nil {
		return nil, errInvalidPageToken
	}
	size := int(req.GetPageSize())
	if size == 0 {
		size = defaultPageSize
	}

	// The store's cutoff reaches Postgres truncated to microseconds, so
	// truncate now too: otherwise a site right at the cutoff could filter
	// one way and be served the other.
	now := time.Now().Truncate(time.Microsecond)
	params := store.ListSiteHealthParams{
		AfterAccountID:  afterAccount,
		AfterSiteID:     afterSite,
		NoContactBefore: now.Add(-noContactAfter),
		Limit:           size + 1,
	}
	if req.HasState() {
		state, ok := sitehealthState(req.GetState())
		if !ok {
			// Validation only lets defined, specified states through, so
			// this is a state siteHealthStates is missing.
			return nil, s.error(fmt.Errorf("no site health state for %v", req.GetState()), "listing site health", "")
		}
		params.State = &state
	}

	found, err := s.store.ListSiteHealth(ctx, params)
	if err != nil {
		return nil, s.error(err, "listing site health", "")
	}

	var next string
	if len(found) > size {
		found = found[:size]
		last := found[size-1]
		next = encodeSiteHealthListToken(last.AccountID, last.ID)
	}

	entries := make([]*siteadmin.ListSiteHealthResponse_Entry, 0, len(found))
	for _, site := range found {
		entries = append(entries, siteadmin.ListSiteHealthResponse_Entry_builder{
			AccountId: new(site.AccountID),
			Site:      siteProtoAt(site, now),
		}.Build())
	}

	return siteadmin.ListSiteHealthResponse_builder{Entries: entries, NextPageToken: new(next)}.Build(), nil
}

// ListSiteHealthEvents returns a page of the changes to the requested
// account's site's health, newest first.
func (s *SiteAdminService) ListSiteHealthEvents(
	ctx context.Context,
	req *siteadmin.ListSiteHealthEventsRequest,
) (*siteadmin.ListSiteHealthEventsResponse, error) {
	events, next, err := s.events(ctx, req.GetAccountId(), req.GetSiteId(), req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}

	return siteadmin.ListSiteHealthEventsResponse_builder{Events: events, NextPageToken: new(next)}.Build(), nil
}

// ListSites returns the requested account's sites, sorted by ID.
func (s *SiteAdminService) ListSites(
	ctx context.Context,
	req *siteadmin.ListSitesRequest,
) (*siteadmin.ListSitesResponse, error) {
	list, err := s.list(ctx, req.GetAccountId())
	if err != nil {
		return nil, err
	}

	return siteadmin.ListSitesResponse_builder{Sites: list}.Build(), nil
}

// decodeSiteHealthListToken reads a ListSiteHealth page token: base64url of
// the last site's "<account-id>/<site-id>". The empty token is the first
// page.
func decodeSiteHealthListToken(token string) (accountID, siteID string, err error) {
	if token == "" {
		return "", "", nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return "", "", fmt.Errorf("decoding page token: %w", err)
	}
	accountID, siteID, ok := strings.Cut(string(raw), "/")
	if !ok {
		return "", "", errors.New("page token has no site")
	}
	if err := identity.ValidateAccountID(accountID); err != nil {
		return "", "", fmt.Errorf("page token account: %w", err)
	}
	if err := identity.ValidateSiteID(siteID); err != nil {
		return "", "", fmt.Errorf("page token site: %w", err)
	}
	return accountID, siteID, nil
}

// encodeSiteHealthListToken returns the ListSiteHealth page token for the
// page after accountID's site siteID.
func encodeSiteHealthListToken(accountID, siteID string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(accountID + "/" + siteID))
}
