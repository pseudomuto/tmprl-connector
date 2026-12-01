package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"

	"github.com/pseudomuto/go/validate"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// Dex says how to reach the Dex broker (key dex): the issuer that signs the
// ID tokens users present, and the gRPC API the control plane uses to manage
// the broker's connectors and clients.
type Dex struct {
	// Issuer is Dex's issuer URL (key issuer). It must be an https URL: the
	// control plane verifies users' tokens against it.
	Issuer string `yaml:"issuer"`

	// WebURL is Dex's in-cluster web endpoint, with the issuer path (key
	// webUrl, e.g. https://dex.tmprl-system.svc:5554/auth). The auth
	// listener proxies logins to it, and the signing keys are fetched from
	// it, since the public Issuer isn't reachable from inside the cluster.
	// Its host may resolve to a private address for that key fetch without
	// being in oidc.allowedPrivateHosts. It must be https with the path
	// /auth.
	WebURL string `yaml:"webUrl"`

	// GRPCAddr is the host:port of Dex's gRPC API (key grpcAddr).
	GRPCAddr string `yaml:"grpcAddr"`

	// CAFile is the PEM bundle of the roots that sign Dex's gRPC server
	// certificate (key caFile). Dex's gRPC API requires mTLS, so it's
	// required, like CertFile and KeyFile.
	CAFile string `yaml:"caFile"`

	// CertFile is the PEM client certificate the control plane presents to
	// Dex's gRPC API (key certFile).
	CertFile string `yaml:"certFile"`

	// KeyFile is the PEM private key for CertFile (key keyFile).
	KeyFile string `yaml:"keyFile"`

	// IgnoredConnectors are the IDs of connectors in Dex that the control
	// plane leaves alone, such as Dex's placeholder "local" connector (key
	// ignoredConnectors). An account's connector ID can't be listed.
	IgnoredConnectors []string `yaml:"ignoredConnectors"`
}

// Validate checks d and reports every problem at once, as a validate.Errors
// whose paths are the YAML keys: Issuer must be an issuer URL the verifier
// would accept (identity.ValidateIssuerURL), WebURL is required and must be
// an https URL with the path /auth, GRPCAddr is required and must be
// a host:port, CAFile, CertFile, and KeyFile are required and must exist, and
// IgnoredConnectors must be unique and can't include an account's connector
// ID.
func (d *Dex) Validate() error {
	return validate.Validate("",
		validate.Field("issuer", d.Issuer, identity.ValidateIssuerURL),
		validate.Field("webUrl", d.WebURL, validate.Required[string](), dexWebURL()),
		validate.Field("grpcAddr", d.GRPCAddr, validate.Required[string](), hostPort()),
		validate.Field("caFile", d.CAFile, validate.Required[string](), fileExists()),
		validate.Field("certFile", d.CertFile, validate.Required[string](), fileExists()),
		validate.Field("keyFile", d.KeyFile, validate.Required[string](), fileExists()),
		validate.Field("ignoredConnectors", d.IgnoredConnectors, validate.Unique[string]()),
		validate.Each("ignoredConnectors", d.IgnoredConnectors, func(id string) validate.Rule {
			return validate.Field("", id, notAccountConnector())
		}),
	)
}

// dexWebURL checks that a string is an https URL with a host and exactly the
// path /auth, and no query, fragment, or user info. An empty string passes,
// so Required reports it alone.
func dexWebURL() validate.Check[string] {
	return func(s string) error {
		if s == "" {
			return nil
		}

		u, err := url.Parse(s)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Path != "/auth" ||
			u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.User != nil {
			return fmt.Errorf("%q must be an https URL with the path /auth", s)
		}

		return nil
	}
}

// hostPort checks that a string is a host:port with both parts non-empty. An
// empty string passes, so Required reports it alone.
func hostPort() validate.Check[string] {
	return func(addr string) error {
		if addr == "" {
			return nil
		}

		host, port, err := net.SplitHostPort(addr)
		if err != nil || host == "" || port == "" {
			return errors.New("is not a valid host:port")
		}

		return nil
	}
}

// notAccountConnector fails for an ID that belongs to an account's connector.
func notAccountConnector() validate.Check[string] {
	return func(id string) error {
		if _, ok := dex.AccountFromConnectorID(id); ok {
			return fmt.Errorf("%q is an account connector ID, which the control plane manages", id)
		}

		return nil
	}
}
