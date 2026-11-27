package identity

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
)

type (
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
)

// ValidateIssuerURL checks an issuer URL: an https URL with a host and without
// user info, query, or fragment. Issuers are compared as exact strings
// everywhere, so it doesn't normalize anything.
func ValidateIssuerURL(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("issuer %q must be an https URL without user info, query, or fragment", issuer)
	}
	return nil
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
// pick how the token is verified; nothing in the token is trusted until that
// verification passes.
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
