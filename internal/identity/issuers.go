package identity

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-logr/logr"
)

const (
	// defaultOIDCHTTPTimeout bounds each discovery and JWKS fetch, so a slow
	// identity provider can't hold up RPCs indefinitely.
	defaultOIDCHTTPTimeout = 10 * time.Second

	// issuerReloadTimeout bounds each reload Run does, so a hung source
	// (e.g. a stuck database query) fails that reload instead of stopping
	// every later one.
	issuerReloadTimeout = 30 * time.Second
)

type (
	// IssuerSource supplies the issuer registrations an IssuerStore trusts,
	// e.g. the control plane's identity providers in Postgres.
	IssuerSource interface {
		// IssuerRegistrations returns every registration to trust. An error
		// keeps the IssuerStore's previous registrations.
		IssuerRegistrations(ctx context.Context) ([]IssuerRegistration, error)
	}

	// IssuerRegistration trusts tokens from Issuer whose aud contains
	// Audience, and maps them to AccountID. Each (Issuer, Audience) pair is
	// registered at most once, so a token matches at most one registration.
	IssuerRegistration struct {
		// Issuer is the issuer's https URL, which is also its tokens' iss.
		Issuer string

		// Audience is the aud the issuer's tokens must contain. One issuer
		// can be registered for several accounts with different audiences.
		Audience string

		// AccountID is the account every user of this registration belongs
		// to. Admins of PlatformAccountID are global admins.
		AccountID string

		// RequireRoleClaim rejects tokens that match none of RoleClaims.
		// Registrations for shared issuers (e.g. Google) need it, with a
		// claim such as hd, or anyone with an account there gets in.
		RequireRoleClaim bool

		// RoleClaims grant roles on top of RoleMember, which every accepted
		// user holds.
		RoleClaims []RoleClaim
	}

	// IssuerStore verifies bearer tokens from registered OpenID Connect
	// issuers and maps them to tenants. It loads its registrations from an
	// IssuerSource, and Run polls it for changes.
	//
	// The account and roles come only from the registration that matches the
	// token's iss and aud, never from the token's own claims, so one
	// account's identity provider can't mint tokens for another account or
	// for the platform. The only claims a registration consults are the role
	// claims it names. A token whose aud matches more than one registration
	// for its issuer is rejected as ambiguous rather than resolved to either.
	//
	// Each issuer's discovery document and keys are fetched the first time one
	// of its tokens is verified and shared by all of its registrations, so an
	// unreachable identity provider only affects its own users.
	IssuerStore struct {
		source IssuerSource
		client *http.Client
		logger logr.Logger

		issuers atomic.Pointer[issuersSnapshot]
		err     string // last reload error, so a persistent one is logged once. Only touched by Run.

		mu        sync.Mutex
		providers map[string]*oidc.Provider // by issuer URL
	}

	issuersSnapshot struct {
		byIssuer map[string][]IssuerRegistration

		// regs is every registration, validated and sorted, to detect
		// changes.
		regs []IssuerRegistration
	}

	// RoleClaim grants Role to a user whose token has a claim called Name
	// that is Value, or is a list that contains Value. Role is RoleMember or
	// RoleAdmin; nothing here can grant RoleGlobalAdmin.
	RoleClaim struct {
		Name  string
		Value string
		Role  Role
	}

	// claimMatch matches a token whose Name claim is Value, or is a list
	// that contains Value.
	claimMatch struct {
		Name  string
		Value string
	}

	// tokenClaims are the claims Verify reads from a verified token.
	tokenClaims struct {
		Subject string `json:"sub"`
		Email   string `json:"email"`
	}
)

// NewIssuerStore loads the registrations from source. Unlike later reloads,
// any error here is fatal: there's no previous version to fall back to.
//
// client fetches discovery documents and keys. When nil, it's
// NewOIDCHTTPClient with the system roots and no private hosts allowed.
func NewIssuerStore(ctx context.Context, source IssuerSource, client *http.Client, logger logr.Logger) (*IssuerStore, error) {
	if client == nil {
		client = NewOIDCHTTPClient(OIDCClientConfig{})
	}

	s := &IssuerStore{
		source:    source,
		client:    client,
		logger:    logger,
		providers: make(map[string]*oidc.Provider),
	}
	if _, err := s.reload(ctx); err != nil {
		return nil, err
	}

	return s, nil
}

// ValidateIssuerRegistration checks one registration with the same rules an
// IssuerStore applies when it loads: the issuer is an https URL without user
// info, query, or fragment; the audience is set; the account ID is valid; and
// every role claim has a name and a value and grants exactly RoleMember or
// RoleAdmin. It doesn't check for duplicates across registrations.
//
// A load is all or nothing, so callers that write registrations to an
// IssuerSource must check them with this first: one invalid row would keep
// every account's issuers from reloading.
func ValidateIssuerRegistration(r IssuerRegistration) error {
	if err := ValidateIssuerURL(r.Issuer); err != nil {
		return err
	}
	if r.Audience == "" {
		return errors.New("audience is required")
	}
	if err := ValidateAccountID(r.AccountID); err != nil {
		return err
	}

	for i, c := range r.RoleClaims {
		if c.Name == "" || c.Value == "" {
			return fmt.Errorf("role claim %d needs a name and a value", i)
		}
		// Exactly one bit, and never RoleGlobalAdmin: only Verify grants
		// that, from admin on the platform account.
		if c.Role != RoleMember && c.Role != RoleAdmin {
			return fmt.Errorf("role claim %d must grant exactly one of member or admin, not %v", i, c.Role)
		}
	}

	return nil
}

// ValidateIssuerURL checks an issuer URL with the rule an IssuerStore applies
// when it loads: an https URL with a host and without user info, query, or
// fragment. Issuers are compared as exact strings everywhere, so it doesn't
// normalize anything.
func ValidateIssuerURL(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("issuer %q must be an https URL without user info, query, or fragment", issuer)
	}
	return nil
}

// Run reloads the registrations every interval until ctx is done. A load
// that fails, takes longer than 30 seconds, or returns any invalid
// registration keeps the previous registrations; the failure is logged once
// until it changes or clears.
func (s *IssuerStore) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.err = s.logReload(ctx, s.err)
		}
	}
}

// Verify checks rawToken against the registration for its issuer and
// audience and returns the tenant it identifies: always a user principal,
// with the account and roles the registration grants. The token must be
// signed by one of the issuer's keys with an asymmetric algorithm, be
// unexpired, have an aud that matches exactly one of the issuer's
// registrations, and have a subject.
func (s *IssuerStore) Verify(ctx context.Context, rawToken string) (Tenant, error) {
	issuer, audiences, err := unverifiedIssuerAndAudience(rawToken)
	if err != nil {
		return Tenant{}, err
	}

	regs, ok := s.issuers.Load().byIssuer[issuer]
	if !ok {
		return Tenant{}, fmt.Errorf("token from unknown issuer %q", issuer)
	}

	// aud is unverified here; it only picks the registration, which then
	// verifies the whole token, aud included.
	var matched []IssuerRegistration
	for _, r := range regs {
		if slices.Contains(audiences, r.Audience) {
			matched = append(matched, r)
		}
	}
	switch len(matched) {
	case 0:
		return Tenant{}, fmt.Errorf("token from %q has no registration for audience %q", issuer, audiences)
	case 1:
	default:
		return Tenant{}, fmt.Errorf("token from %q is ambiguous: its audiences match %d registrations", issuer, len(matched))
	}
	reg := matched[0]

	provider, err := s.provider(ctx, issuer)
	if err != nil {
		return Tenant{}, err
	}

	token, err := provider.Verifier(&oidc.Config{ClientID: reg.Audience}).Verify(ctx, rawToken)
	if err != nil {
		return Tenant{}, fmt.Errorf("verifying token from %q: %w", issuer, err)
	}

	var claims tokenClaims
	if err := token.Claims(&claims); err != nil {
		return Tenant{}, fmt.Errorf("reading claims from %q token: %w", issuer, err)
	}
	if claims.Subject == "" {
		return Tenant{}, fmt.Errorf("token from %q has no sub claim", issuer)
	}

	roles, err := reg.roles(token)
	if err != nil {
		return Tenant{}, err
	}

	return Tenant{
		AccountID: reg.AccountID,
		Roles:     roles,
		Principal: Principal{Kind: PrincipalUser, Name: claims.Subject, Email: claims.Email},
	}, nil
}

// provider returns the cached provider for issuer, discovering it on first
// use. Discovery runs outside the lock, so a slow issuer doesn't block the
// others; concurrent first uses may each discover, and the first to finish
// wins. A provider for an issuer that was unregistered meanwhile isn't
// cached, so it can't outlive its registration.
func (s *IssuerStore) provider(ctx context.Context, issuer string) (*oidc.Provider, error) {
	s.mu.Lock()
	p, ok := s.providers[issuer]
	s.mu.Unlock()
	if ok {
		return p, nil
	}

	p, err := oidc.NewProvider(oidc.ClientContext(ctx, s.client), issuer)
	if err != nil {
		return nil, fmt.Errorf("discovering OIDC issuer %q: %w", issuer, err)
	}
	if err := requireHTTPSKeySet(p); err != nil {
		return nil, fmt.Errorf("discovering OIDC issuer %q: %w", issuer, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if cached, ok := s.providers[issuer]; ok {
		return cached, nil
	}
	if _, registered := s.issuers.Load().byIssuer[issuer]; registered {
		s.providers[issuer] = p
	}
	return p, nil
}

// reload loads the registrations and swaps them in if every one is valid.
// It reports whether they changed. On error the previous registrations stay
// in place.
func (s *IssuerStore) reload(ctx context.Context) (bool, error) {
	regs, err := s.source.IssuerRegistrations(ctx)
	if err != nil {
		return false, fmt.Errorf("loading OIDC issuer registrations: %w", err)
	}

	regs, byIssuer, err := validateRegistrations(regs)
	if err != nil {
		return false, fmt.Errorf("validating OIDC issuer registrations: %w", err)
	}
	if prev := s.issuers.Load(); prev != nil && reflect.DeepEqual(prev.regs, regs) {
		return false, nil
	}

	// Store before pruning, so provider() never caches an issuer that this
	// load removed.
	s.issuers.Store(&issuersSnapshot{byIssuer: byIssuer, regs: regs})
	s.pruneProviders(byIssuer)
	return true, nil
}

// pruneProviders drops cached providers for issuers that are no longer
// registered.
func (s *IssuerStore) pruneProviders(byIssuer map[string][]IssuerRegistration) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for issuer := range s.providers {
		if _, ok := byIssuer[issuer]; !ok {
			delete(s.providers, issuer)
		}
	}
}

func (s *IssuerStore) logReload(ctx context.Context, prevErr string) string {
	reloadCtx, cancel := context.WithTimeout(ctx, issuerReloadTimeout)
	defer cancel()

	changed, err := s.reload(reloadCtx)
	if err != nil {
		if ctx.Err() != nil {
			// Shutting down; the failure is the cancellation, not the source.
			return prevErr
		}
		if err.Error() != prevErr {
			s.logger.Error(err, "reloading OIDC issuers failed; still using the previous version")
		}
		return err.Error()
	}

	switch {
	case changed:
		s.logger.Info("reloaded OIDC issuers")
	case prevErr != "":
		s.logger.Info("OIDC issuers are valid again")
	}
	return ""
}

// roles returns the roles r grants the holder of token (see grantRoles).
func (r IssuerRegistration) roles(token *oidc.IDToken) (Role, error) {
	return grantRoles(r.AccountID, r.RequireRoleClaim, r.RoleClaims, token, r.Issuer)
}

// matches reports whether token has the claim m names with m's value. An
// unset match never matches.
func (m claimMatch) matches(token *oidc.IDToken) (bool, error) {
	if m.Name == "" {
		return false, nil
	}

	var claims map[string]json.RawMessage
	if err := token.Claims(&claims); err != nil {
		return false, err
	}
	raw, ok := claims[m.Name]
	if !ok {
		return false, nil
	}

	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return single == m.Value, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return slices.Contains(list, m.Value), nil
	}

	// Some other type (number, object, ...): not a match.
	return false, nil
}

// validateRegistrations checks every registration, all or nothing: each
// issuer must be an https URL, each account ID valid, each role claim grant
// RoleMember or RoleAdmin, and each (issuer, audience) pair be registered
// once. It returns a sorted copy and the registrations grouped by issuer.
func validateRegistrations(regs []IssuerRegistration) ([]IssuerRegistration, map[string][]IssuerRegistration, error) {
	regs = slices.Clone(regs)
	for i := range regs {
		regs[i].RoleClaims = slices.Clone(regs[i].RoleClaims)
	}
	slices.SortFunc(regs, func(a, b IssuerRegistration) int {
		return cmp.Or(cmp.Compare(a.Issuer, b.Issuer), cmp.Compare(a.Audience, b.Audience))
	})

	byIssuer := make(map[string][]IssuerRegistration)
	for _, r := range regs {
		if err := ValidateIssuerRegistration(r); err != nil {
			return nil, nil, fmt.Errorf("issuer %q audience %q account %q: %w", r.Issuer, r.Audience, r.AccountID, err)
		}

		if slices.ContainsFunc(byIssuer[r.Issuer], func(o IssuerRegistration) bool { return o.Audience == r.Audience }) {
			return nil, nil, fmt.Errorf("issuer %q audience %q is registered more than once", r.Issuer, r.Audience)
		}
		byIssuer[r.Issuer] = append(byIssuer[r.Issuer], r)
	}

	return regs, byIssuer, nil
}

// requireHTTPSKeySet fails unless p's discovery document has an https
// jwks_uri, so its keys are never fetched over plain HTTP.
func requireHTTPSKeySet(p *oidc.Provider) error {
	var doc struct {
		JWKSURI string `json:"jwks_uri"`
	}
	if err := p.Claims(&doc); err != nil {
		return fmt.Errorf("reading discovery document: %w", err)
	}

	u, err := url.Parse(doc.JWKSURI)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("discovery document's jwks_uri must be an https URL")
	}
	return nil
}

// unverifiedIssuerAndAudience returns the iss and aud claims of a JWT
// without verifying it. aud may be a string or a list. They're only used to
// pick which registration verifies the token; nothing in the token is
// trusted until that verification passes.
func unverifiedIssuerAndAudience(rawToken string) (string, []string, error) {
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 {
		return "", nil, errors.New("malformed token: want a JWT with 3 parts")
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", nil, fmt.Errorf("malformed token payload: %w", err)
	}

	var claims struct {
		Issuer   string          `json:"iss"`
		Audience json.RawMessage `json:"aud"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", nil, fmt.Errorf("malformed token payload: %w", err)
	}
	if claims.Issuer == "" {
		return "", nil, errors.New("malformed token: no iss claim")
	}

	if len(claims.Audience) == 0 {
		return claims.Issuer, nil, nil
	}
	var single string
	if err := json.Unmarshal(claims.Audience, &single); err == nil {
		return claims.Issuer, []string{single}, nil
	}
	var list []string
	if err := json.Unmarshal(claims.Audience, &list); err != nil {
		return "", nil, errors.New("malformed token: aud must be a string or a list of strings")
	}

	return claims.Issuer, list, nil
}

// grantRoles returns the roles a token grants within accountID: RoleMember,
// plus the role of every claim in claims the token matches, plus
// RoleGlobalAdmin for an admin of PlatformAccountID. It fails if
// requireRoleClaim is set and the token matches none. source names where the
// token came from, for errors.
func grantRoles(accountID string, requireRoleClaim bool, claims []RoleClaim, token *oidc.IDToken, source string) (Role, error) {
	var (
		roles   Role
		matched bool
	)
	for _, c := range claims {
		ok, err := claimMatch{Name: c.Name, Value: c.Value}.matches(token)
		if err != nil {
			return 0, fmt.Errorf("reading %q claim from %q token: %w", c.Name, source, err)
		}
		if ok {
			roles |= c.Role
			matched = true
		}
	}
	if requireRoleClaim && !matched {
		// Without a matching claim the token identifies nobody this
		// registration trusts, e.g. any user of a shared issuer.
		return 0, fmt.Errorf("token from %q matches none of its registration's role claims", source)
	}

	roles |= RoleMember
	// accountID comes from the registration, never the token, so only the
	// platform account's own providers can make a global admin.
	if accountID == PlatformAccountID && roles&RoleAdmin != 0 {
		roles |= RoleGlobalAdmin
	}
	return roles, nil
}
