package dex

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// maxNameLen bounds a connector's display name, in characters.
const maxNameLen = 100

var (
	// ErrInvalidSpec wraps every reason a ConnectorSpec is rejected.
	ErrInvalidSpec = errors.New("invalid connector spec")

	// ErrForbiddenIssuer means an issuer's host doesn't resolve only to
	// public addresses, so Dex mustn't be told to fetch it.
	ErrForbiddenIssuer = errors.New("issuer must resolve only to public addresses")

	// roleClaimNames are the token claims Dex emits that a role claim may
	// match. Dex's claims are fixed, so a claim on anything else could never
	// match.
	roleClaimNames = []string{"groups", "email", "email_verified"}
)

type (
	// Resolver is the part of *net.Resolver the issuer check uses.
	Resolver interface {
		LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
	}
)

// validate checks s before it's written to Dex. requireSecret is set on
// create; on update an empty secret keeps the current one.
func (s ConnectorSpec) validate(requireSecret bool) error {
	if n := utf8.RuneCountInString(s.Name); n == 0 || n > maxNameLen {
		return fmt.Errorf("%w: name must be 1 to %d characters", ErrInvalidSpec, maxNameLen)
	}
	if err := identity.ValidateIssuerURL(s.OIDC.Issuer); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSpec, err)
	}
	if s.OIDC.ClientID == "" {
		return fmt.Errorf("%w: client ID is required", ErrInvalidSpec)
	}
	if requireSecret && s.OIDC.ClientSecret == "" {
		return fmt.Errorf("%w: client secret is required", ErrInvalidSpec)
	}
	for i, g := range s.OIDC.GroupsFromClaims {
		if len(g.Claims) == 0 {
			return fmt.Errorf("%w: groups from claims entry %d names no claims", ErrInvalidSpec, i)
		}
	}
	if s.RequireRoleClaim && len(s.RoleClaims) == 0 {
		return fmt.Errorf("%w: requiring a role claim needs at least one", ErrInvalidSpec)
	}
	for _, c := range s.RoleClaims {
		if !slices.Contains(roleClaimNames, c.Name) {
			return fmt.Errorf("%w: role claim on %q, but Dex only emits %s",
				ErrInvalidSpec, c.Name, strings.Join(roleClaimNames, ", "))
		}
		if c.Value == "" {
			return fmt.Errorf("%w: role claim on %q has no value", ErrInvalidSpec, c.Name)
		}
		if c.Role != identity.RoleMember && c.Role != identity.RoleAdmin {
			return fmt.Errorf("%w: role claim %q=%q can only grant member or admin", ErrInvalidSpec, c.Name, c.Value)
		}
	}

	return nil
}

// checkIssuerHost fails unless issuer's host resolves only to public
// addresses (identity.IsInternalAddr), or is in allowed (exact, ignoring
// case). Any internal address fails, not just the first, as does a host that
// doesn't resolve. Dex re-resolves when it fetches, so this can't stop DNS
// rebinding; the egress NetworkPolicy on Dex does.
func checkIssuerHost(ctx context.Context, r Resolver, issuer string, allowed []string) error {
	u, err := url.Parse(issuer)
	if err != nil {
		return fmt.Errorf("parsing issuer %q: %w", issuer, err)
	}

	host := u.Hostname()
	if slices.ContainsFunc(allowed, func(a string) bool { return strings.EqualFold(a, host) }) {
		return nil
	}

	if ip, err := netip.ParseAddr(host); err == nil {
		if identity.IsInternalAddr(ip) {
			return fmt.Errorf("issuer host %s: %w", ip, ErrForbiddenIssuer)
		}
		return nil
	}

	addrs, err := r.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("resolving issuer host %q: %w", host, err)
	}
	if len(addrs) == 0 {
		return fmt.Errorf("issuer host %q resolves to no addresses: %w", host, ErrForbiddenIssuer)
	}
	for _, ip := range addrs {
		if identity.IsInternalAddr(ip) {
			return fmt.Errorf("issuer host %q resolves to %s: %w", host, ip, ErrForbiddenIssuer)
		}
	}

	return nil
}
