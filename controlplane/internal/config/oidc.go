package config

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"

	"github.com/pseudomuto/go/validate"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// maxHostnameLength is the longest DNS name, in its text form.
	maxHostnameLength = 253

	// issuersFileRemoved explains what replaced the retired issuersFile key.
	issuersFileRemoved = "was removed: identity providers now live in the database; run " +
		"`controlplane bootstrap` for the platform provider, then register the others through " +
		"identityadmin.v1.IdentityAdminService"
)

// hostnamePattern matches a DNS name: dot-separated labels of letters,
// digits, and inner hyphens.
var hostnamePattern = regexp.MustCompile(
	`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

// OIDC configures how the control plane fetches OpenID Connect providers'
// discovery documents and keys (key oidc). The providers themselves live in
// the database, not in the config file.
type OIDC struct {
	// CAFile is an optional PEM bundle of extra root CAs, on top of the
	// system roots, to trust when fetching providers' discovery documents and
	// keys, for identity providers behind a private CA (key caFile).
	CAFile string `yaml:"caFile"`

	// AllowedPrivateHosts are hostnames (or IP literals), matched exactly,
	// whose discovery documents and keys may be fetched even though they
	// resolve to loopback, private, link-local, or CGNAT addresses, e.g. an
	// in-cluster identity provider (key allowedPrivateHosts). Every other
	// host must resolve to a public address, so an issuer registered through
	// the API can't reach the control plane's own network.
	AllowedPrivateHosts []string `yaml:"allowedPrivateHosts"`

	// SharedIssuers are issuer URLs, matched exactly, that account admins
	// may register through identity.v1.IdentityService even when another
	// account already registers them, each with its own audience (key
	// sharedIssuers). Every other issuer stays exclusive to the first
	// account that registers it, so one account can't make another's
	// tokens ambiguous. Only list issuers whose ID tokens carry a single
	// audience per client, such as https://accounts.google.com.
	SharedIssuers []string `yaml:"sharedIssuers"`

	// RemovedIssuersFile is the retired issuersFile key. It's only decoded
	// so a config that still sets it fails with what to do instead, rather
	// than a bare unknown-field error. Validate rejects any value.
	RemovedIssuersFile string `yaml:"issuersFile"`
}

// Validate checks o and reports every problem at once, as a validate.Errors
// whose paths are the YAML keys: CAFile must exist if set, every
// AllowedPrivateHosts entry must be a hostname or IP literal, with no scheme,
// port, or path, every SharedIssuers entry must be an issuer URL the issuer
// store would load (identity.ValidateIssuerURL) and appear only once, and
// the removed issuersFile key must not be set.
func (o *OIDC) Validate() error {
	return validate.Validate("",
		validate.Field("caFile", o.CAFile, fileExists()),
		validate.Field("issuersFile", o.RemovedIssuersFile, notIssuersFile()),
		validate.Each("allowedPrivateHosts", o.AllowedPrivateHosts, func(h string) validate.Rule {
			return validate.Field("", h, hostname())
		}),
		validate.Field("sharedIssuers", o.SharedIssuers, validate.Unique[string]()),
		validate.Each("sharedIssuers", o.SharedIssuers, func(i string) validate.Rule {
			return validate.Field("", i, identity.ValidateIssuerURL)
		}),
	)
}

// notIssuersFile fails if the removed issuersFile key is set, saying what
// replaced it.
func notIssuersFile() validate.Check[string] {
	return func(v string) error {
		if v != "" {
			return errors.New(issuersFileRemoved)
		}

		return nil
	}
}

// hostname checks that a string is a DNS name or an IP literal.
func hostname() validate.Check[string] {
	return func(h string) error {
		if _, err := netip.ParseAddr(h); err == nil {
			return nil
		}

		if len(h) > maxHostnameLength || !hostnamePattern.MatchString(h) {
			return fmt.Errorf("%q is not a hostname", h)
		}

		return nil
	}
}
