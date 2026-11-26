package identity

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-logr/logr"
	"sigs.k8s.io/yaml"
)

// defaultOIDCHTTPTimeout bounds each discovery and JWKS fetch, so a slow
// identity provider can't hold up RPCs indefinitely.
const defaultOIDCHTTPTimeout = 10 * time.Second

type (
	// IssuerStore verifies bearer tokens from registered OpenID Connect
	// issuers and maps them to tenants. It reloads its registrations from a
	// YAML file:
	//
	//	platform:                       # optional; global admins
	//	  issuer: https://ops.example.com
	//	  audience: tmprl-connector
	//	  requiredClaim: {name: groups, value: tmprl-platform-admins}  # optional
	//	accounts:
	//	  - issuer: https://idp.acme.example.com
	//	    account: acmeco
	//	    audience: tmprl-connector
	//	    accountAdminClaim: {name: groups, value: tmprl-owners}      # optional
	//
	// The account and roles come only from the registration that matches the
	// token's issuer, never from the token's own claims, so one account's
	// identity provider can't mint tokens for another account or for the
	// platform. The one claim a registration can consult is the one it names.
	//
	// Each issuer's discovery document and keys are fetched the first time one
	// of its tokens is verified, so an unreachable identity provider only
	// affects its own users.
	IssuerStore struct {
		file   string
		client *http.Client
		logger logr.Logger

		issuers atomic.Pointer[issuersSnapshot]
		err     string // last reload error, so a persistent one is logged once. Only touched by Run.

		mu        sync.Mutex
		verifiers map[issuerRegistration]*oidc.IDTokenVerifier
	}

	issuersSnapshot struct {
		byIssuer map[string]issuerRegistration
		raw      []byte // file contents, to detect changes
	}

	// issuerRegistration is one issuer the store trusts. It's comparable so it
	// can key the verifier cache: a changed registration gets a new verifier.
	issuerRegistration struct {
		issuer   string
		audience string

		// platform is set for the platform issuer, whose users are global
		// admins. accountID is empty for it.
		platform  bool
		accountID string

		// adminClaim is requiredClaim for the platform issuer and
		// accountAdminClaim for an account issuer. Unset when name is empty.
		adminClaim claimMatch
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
		Name  string `json:"name"`
		Value string `json:"value"`
	}

	issuersFile struct {
		Platform *platformIssuerEntry `json:"platform"`
		Accounts []accountIssuerEntry `json:"accounts"`
	}

	platformIssuerEntry struct {
		Issuer        string      `json:"issuer"`
		Audience      string      `json:"audience"`
		RequiredClaim *claimMatch `json:"requiredClaim"`
	}

	accountIssuerEntry struct {
		Issuer            string      `json:"issuer"`
		Account           string      `json:"account"`
		Audience          string      `json:"audience"`
		AccountAdminClaim *claimMatch `json:"accountAdminClaim"`
	}

	// tokenClaims are the claims Verify reads from a verified token.
	tokenClaims struct {
		Subject string `json:"sub"`
		Email   string `json:"email"`
	}
)

// NewIssuerStore loads the issuers file. Unlike later reloads, any error here
// is fatal: there's no previous version to fall back to.
//
// client fetches discovery documents and keys. When nil, a client with a
// 10 second timeout is used.
func NewIssuerStore(file string, client *http.Client, logger logr.Logger) (*IssuerStore, error) {
	if client == nil {
		client = &http.Client{Timeout: defaultOIDCHTTPTimeout}
	}

	s := &IssuerStore{
		file:      file,
		client:    client,
		logger:    logger,
		verifiers: make(map[issuerRegistration]*oidc.IDTokenVerifier),
	}
	if _, err := s.reload(); err != nil {
		return nil, err
	}

	return s, nil
}

// Run reloads the issuers file every interval until ctx is done. A file that
// fails to load or parse keeps the previous registrations; the failure is
// logged once until it changes or clears.
func (s *IssuerStore) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.err = s.logReload(s.err)
		}
	}
}

// Verify checks rawToken against the registration for its issuer and returns
// the tenant it identifies: always a user principal, with the account and
// roles the registration grants. The token must be signed by one of the
// issuer's keys with an asymmetric algorithm, be unexpired, include the
// registration's audience, and have a subject.
func (s *IssuerStore) Verify(ctx context.Context, rawToken string) (Tenant, error) {
	issuer, err := unverifiedIssuer(rawToken)
	if err != nil {
		return Tenant{}, err
	}

	reg, ok := s.issuers.Load().byIssuer[issuer]
	if !ok {
		return Tenant{}, fmt.Errorf("token from unknown issuer %q", issuer)
	}

	verifier, err := s.verifier(ctx, reg)
	if err != nil {
		return Tenant{}, err
	}

	token, err := verifier.Verify(ctx, rawToken)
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

	hasAdminClaim, err := reg.adminClaim.matches(token)
	if err != nil {
		return Tenant{}, fmt.Errorf("reading %q claim from %q token: %w", reg.adminClaim.Name, issuer, err)
	}

	tenant := Tenant{
		AccountID: reg.accountID,
		Principal: Principal{Kind: PrincipalUser, Name: claims.Subject, Email: claims.Email},
	}
	switch {
	case reg.platform && !hasAdminClaim:
		// Platform users have no account to fall back to, so a token without
		// the required claim identifies nobody.
		return Tenant{}, fmt.Errorf("platform token is missing required claim %q", reg.adminClaim.Name)
	case reg.platform:
		tenant.Roles = RoleGlobalAdmin
	case hasAdminClaim:
		tenant.Roles = RoleMember | RoleAdmin
	default:
		tenant.Roles = RoleMember
	}

	return tenant, nil
}

// verifier returns the cached verifier for reg, discovering the issuer on
// first use. Discovery runs outside the lock, so a slow issuer doesn't block
// the others; concurrent first uses may each discover, and the first to
// finish wins.
func (s *IssuerStore) verifier(ctx context.Context, reg issuerRegistration) (*oidc.IDTokenVerifier, error) {
	s.mu.Lock()
	v, ok := s.verifiers[reg]
	s.mu.Unlock()
	if ok {
		return v, nil
	}

	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, s.client), reg.issuer)
	if err != nil {
		return nil, fmt.Errorf("discovering OIDC issuer %q: %w", reg.issuer, err)
	}
	v = provider.Verifier(&oidc.Config{ClientID: reg.audience})

	s.mu.Lock()
	defer s.mu.Unlock()
	if cached, ok := s.verifiers[reg]; ok {
		return cached, nil
	}
	s.verifiers[reg] = v
	return v, nil
}

// reload re-reads the issuers file and swaps it in if it parses. It reports
// whether it changed. On error the previous registrations stay in place.
func (s *IssuerStore) reload() (bool, error) {
	raw, err := os.ReadFile(s.file)
	if err != nil {
		return false, fmt.Errorf("reading OIDC issuers: %w", err)
	}
	if prev := s.issuers.Load(); prev != nil && bytes.Equal(prev.raw, raw) {
		return false, nil
	}

	byIssuer, err := parseIssuers(raw)
	if err != nil {
		return false, fmt.Errorf("parsing OIDC issuers %s: %w", s.file, err)
	}

	s.issuers.Store(&issuersSnapshot{byIssuer: byIssuer, raw: raw})
	s.pruneVerifiers(byIssuer)
	return true, nil
}

// pruneVerifiers drops cached verifiers for registrations that no longer
// exist, so removed or changed issuers don't linger.
func (s *IssuerStore) pruneVerifiers(byIssuer map[string]issuerRegistration) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for reg := range s.verifiers {
		if byIssuer[reg.issuer] != reg {
			delete(s.verifiers, reg)
		}
	}
}

func (s *IssuerStore) logReload(prevErr string) string {
	changed, err := s.reload()
	if err != nil {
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

func (m *claimMatch) validate(field string) error {
	if m != nil && (m.Name == "" || m.Value == "") {
		return fmt.Errorf("%s needs a name and a value", field)
	}
	return nil
}

func (m *claimMatch) orZero() claimMatch {
	if m == nil {
		return claimMatch{}
	}
	return *m
}

// parseIssuers parses and validates an issuers file. Every issuer must be an
// https URL registered once, across the platform entry and all accounts.
func parseIssuers(raw []byte) (map[string]issuerRegistration, error) {
	var f issuersFile
	if err := yaml.UnmarshalStrict(raw, &f); err != nil {
		return nil, err
	}

	byIssuer := make(map[string]issuerRegistration)
	add := func(reg issuerRegistration) error {
		if err := validateIssuerURL(reg.issuer); err != nil {
			return err
		}
		if reg.audience == "" {
			return fmt.Errorf("issuer %q: audience is required", reg.issuer)
		}
		if _, dup := byIssuer[reg.issuer]; dup {
			return fmt.Errorf("issuer %q is registered more than once", reg.issuer)
		}
		byIssuer[reg.issuer] = reg
		return nil
	}

	if p := f.Platform; p != nil {
		if err := p.RequiredClaim.validate("platform requiredClaim"); err != nil {
			return nil, err
		}
		reg := issuerRegistration{
			issuer:     p.Issuer,
			audience:   p.Audience,
			platform:   true,
			adminClaim: p.RequiredClaim.orZero(),
		}
		if err := add(reg); err != nil {
			return nil, fmt.Errorf("platform: %w", err)
		}
	}

	for i, a := range f.Accounts {
		if err := ValidateAccountID(a.Account); err != nil {
			return nil, fmt.Errorf("accounts[%d]: %w", i, err)
		}
		if err := a.AccountAdminClaim.validate("accountAdminClaim"); err != nil {
			return nil, fmt.Errorf("accounts[%d]: %w", i, err)
		}
		reg := issuerRegistration{
			issuer:     a.Issuer,
			audience:   a.Audience,
			accountID:  a.Account,
			adminClaim: a.AccountAdminClaim.orZero(),
		}
		if err := add(reg); err != nil {
			return nil, fmt.Errorf("accounts[%d]: %w", i, err)
		}
	}

	return byIssuer, nil
}

func validateIssuerURL(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("issuer %q must be an https URL without user info, query, or fragment", issuer)
	}
	return nil
}

// unverifiedIssuer returns the iss claim of a JWT without verifying it. It's
// only used to pick which registration verifies the token; nothing else in
// the token is trusted until that verification passes.
func unverifiedIssuer(rawToken string) (string, error) {
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 {
		return "", errors.New("malformed token: want a JWT with 3 parts")
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", fmt.Errorf("malformed token payload: %w", err)
	}

	var claims struct {
		Issuer string `json:"iss"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", fmt.Errorf("malformed token payload: %w", err)
	}
	if claims.Issuer == "" {
		return "", errors.New("malformed token: no iss claim")
	}

	return claims.Issuer, nil
}
