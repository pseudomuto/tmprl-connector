package config

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"

	"github.com/pseudomuto/go/validate"
)

const (
	// maxHostnameLength is the longest DNS name, in its text form.
	maxHostnameLength = 253

	// issuersFileRemoved explains what replaced the retired issuersFile key.
	issuersFileRemoved = "was removed: identity providers now live in the Dex broker; run " +
		"`controlplane bootstrap` for the platform's connector, then register the others through " +
		"identityadmin.v1.IdentityAdminService"

	// sharedIssuersRemoved explains why the retired sharedIssuers key is gone.
	sharedIssuersRemoved = "was removed: issuers are no longer exclusive to an account; delete this key"
)

// hostnamePattern matches a DNS name: dot-separated labels of letters,
// digits, and inner hyphens.
var hostnamePattern = regexp.MustCompile(
	`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

// OIDC configures the client that fetches the Dex broker's discovery
// document and keys, and which in-cluster issuers an account's connector may
// name (key oidc). The identity providers themselves live in Dex, not in the
// config file.
type OIDC struct {
	// CAFile is an optional PEM bundle of extra root CAs, on top of the
	// system roots, to trust when fetching Dex's discovery document and keys,
	// e.g. when Dex serves a certificate from a private CA (key caFile).
	CAFile string `yaml:"caFile"`

	// AllowedPrivateHosts are hostnames (or IP literals), matched exactly,
	// that may resolve to loopback, private, link-local, or CGNAT addresses
	// (key allowedPrivateHosts). It covers two things: the broker
	// verifier's fetches, and connectors whose issuer is an in-cluster
	// identity provider. Every other host must resolve to a public address,
	// so an issuer registered through the API can't point Dex at the
	// cluster's own network. Dex.WebURL's host needn't be listed: the
	// verifier may fetch keys from it regardless, and connectors may never
	// use Dex's own hosts, listed or not.
	AllowedPrivateHosts []string `yaml:"allowedPrivateHosts"`

	// RemovedIssuersFile is the retired issuersFile key. It's only decoded
	// so a config that still sets it fails with what to do instead, rather
	// than a bare unknown-field error. Validate rejects any value.
	RemovedIssuersFile string `yaml:"issuersFile"`

	// RemovedSharedIssuers is the retired sharedIssuers key. It's only decoded
	// so a config that still sets it fails with why it's gone, rather than a
	// bare unknown-field error. Validate rejects any value.
	RemovedSharedIssuers []string `yaml:"sharedIssuers"`
}

// Validate checks o and reports every problem at once, as a validate.Errors
// whose paths are the YAML keys: CAFile must exist if set, every
// AllowedPrivateHosts entry must be a hostname or IP literal, with no scheme,
// port, or path, and the removed issuersFile and sharedIssuers keys must not
// be set.
func (o *OIDC) Validate() error {
	return validate.Validate("",
		validate.Field("caFile", o.CAFile, fileExists()),
		validate.Field("issuersFile", o.RemovedIssuersFile, notIssuersFile()),
		validate.Field("sharedIssuers", o.RemovedSharedIssuers, notSharedIssuers()),
		validate.Each("allowedPrivateHosts", o.AllowedPrivateHosts, func(h string) validate.Rule {
			return validate.Field("", h, hostname())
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

// notSharedIssuers fails if the removed sharedIssuers key is set, saying why
// it's gone.
func notSharedIssuers() validate.Check[[]string] {
	return func(v []string) error {
		if len(v) > 0 {
			return errors.New(sharedIssuersRemoved)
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
