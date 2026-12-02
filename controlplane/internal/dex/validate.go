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

	"github.com/pseudomuto/go/validate"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// maxNameLen bounds a connector's display name, in characters.
const maxNameLen = 100

var (
	// ErrInvalidSpec wraps every reason a ConnectorSpec is rejected.
	ErrInvalidSpec = errors.New("invalid connector spec")

	// ErrForbiddenIssuer means Dex mustn't be told to fetch an issuer
	// because its host doesn't resolve only to public addresses.
	ErrForbiddenIssuer = errors.New("issuer must resolve only to public addresses")

	// ErrBrokerIssuer means an issuer's host is the broker's own
	// (Config.Issuer's or Config.WebURL's host), so a connector there would
	// federate Dex to itself.
	ErrBrokerIssuer = errors.New("issuer is the broker's own")

	// ErrIssuerLookup means an issuer's host couldn't be resolved.
	ErrIssuerLookup = errors.New("issuer host lookup failed")

	// roleClaimNames are the token claims Dex emits that a role claim may
	// match. Dex's claims are fixed, so a claim on anything else could never
	// match.
	roleClaimNames = []string{"groups", "email", "email_verified"}
)

// Resolver is the part of *net.Resolver the issuer check uses.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// validate checks s before it's written to Dex and reports every problem at
// once, as a validate.Errors wrapped in ErrInvalidSpec. requireSecret is set
// on create; on update an empty secret keeps the current one.
func (s ConnectorSpec) validate(requireSecret bool) error {
	err := validate.Validate("",
		validate.Field("name", s.Name, nameLength()),
		validate.Nested("oidc", s.OIDC),
		// Only a create needs the secret; on update an empty one keeps the
		// stored secret, so it isn't part of OIDCConnector.Validate.
		validate.When(requireSecret, validate.Group("oidc",
			validate.Field("clientSecret", s.OIDC.ClientSecret, validate.Required[string]()),
		)),
		validate.When(s.RequireRoleClaim,
			validate.Field("roleClaims", s.RoleClaims, notEmpty[identity.RoleClaim]()),
		),
		validate.Each("roleClaims", s.RoleClaims, func(c identity.RoleClaim) validate.Rule {
			return validate.Group("",
				validate.Field("name", c.Name, oneOf(roleClaimNames)),
				validate.Field("value", c.Value, validate.Required[string]()),
				validate.Field("role", c.Role, grantableRole()),
			)
		}),
	)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSpec, err)
	}

	return nil
}

// Validate checks the connector's shape. It doesn't require ClientSecret,
// which only a create needs, and doesn't resolve the issuer; writes through
// Client check both.
func (o OIDCConnector) Validate() error {
	return validate.Validate("",
		validate.Field("issuer", o.Issuer, issuerURL()),
		validate.Field("clientID", o.ClientID, validate.Required[string]()),
		validate.EachNested("groupsFromClaims", o.GroupsFromClaims),
	)
}

// Validate checks the entry names at least one claim to build a group from.
func (g GroupFromClaims) Validate() error {
	return validate.Validate("",
		validate.Field("claims", g.Claims, notEmpty[string]()),
	)
}

// checkNotBroker fails with ErrBrokerIssuer if issuer's host is one of
// brokerHosts (ignoring case, port, and one trailing dot), the hosts Dex
// itself is served on.
// A connector there would federate Dex to itself, so it's refused even when
// the host is an allowed private host.
func checkNotBroker(issuer string, brokerHosts []string) error {
	u, err := url.Parse(issuer)
	if err != nil {
		return fmt.Errorf("parsing issuer %q: %w", issuer, err)
	}

	host := strings.TrimSuffix(u.Hostname(), ".")
	isHost := func(b string) bool { return strings.EqualFold(strings.TrimSuffix(b, "."), host) }
	if slices.ContainsFunc(brokerHosts, isHost) {
		return fmt.Errorf("issuer host %q is the broker's own: %w", host, ErrBrokerIssuer)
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
		return fmt.Errorf("resolving issuer host %q: %w: %w", host, ErrIssuerLookup, err)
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

// nameLength checks a connector's display name is 1 to maxNameLen
// characters.
func nameLength() validate.Check[string] {
	return func(name string) error {
		if n := utf8.RuneCountInString(name); n == 0 || n > maxNameLen {
			return fmt.Errorf("must be 1 to %d characters", maxNameLen)
		}
		return nil
	}
}

// issuerURL checks an issuer with identity.ValidateIssuerURL.
func issuerURL() validate.Check[string] {
	return identity.ValidateIssuerURL
}

// notEmpty checks a slice has at least one element.
func notEmpty[T any]() validate.Check[[]T] {
	return func(vals []T) error {
		if len(vals) == 0 {
			return errors.New("needs at least one")
		}
		return nil
	}
}

// oneOf checks a value is one of allowed.
func oneOf(allowed []string) validate.Check[string] {
	return func(v string) error {
		if !slices.Contains(allowed, v) {
			return fmt.Errorf("%q isn't one of %s", v, strings.Join(allowed, ", "))
		}
		return nil
	}
}

// grantableRole checks a role is one a claim may grant: member or admin.
func grantableRole() validate.Check[identity.Role] {
	return func(r identity.Role) error {
		if r != identity.RoleMember && r != identity.RoleAdmin {
			return errors.New("must be member or admin")
		}
		return nil
	}
}
