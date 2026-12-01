package config

import (
	"fmt"
	"net/url"

	"github.com/pseudomuto/go/validate"
)

// Auth is the auth listener (key auth): an unauthenticated HTTPS port that
// serves the login discovery document and proxies the login paths to Dex.
// Its Listener keys (addr, key, cert) sit inline; a missing key or cert falls
// back to the API listener's.
type Auth struct {
	// Listener is where the auth listener listens (keys addr, key, cert).
	Listener Listener `yaml:",inline"`

	// PublicURL is the https URL users reach the auth listener at (key
	// publicUrl, e.g. https://cp.example.com). It has no path. Dex's issuer
	// is this plus /auth.
	PublicURL string `yaml:"publicUrl"`

	// GRPCAddress is the host:port the ctl CLI calls the gRPC API at after
	// logging in (key grpcAddress). It's served in the discovery document.
	GRPCAddress string `yaml:"grpcAddress"`
}

// Validate checks a and reports every problem at once, as a validate.Errors
// whose paths are the YAML keys: Listener must pass its own Validate (addr
// is required; key and cert must be set together or not at all, since a
// missing pair falls back to the API listener's), PublicURL is required and
// must be an https URL with a host and no path, query, fragment, or user
// info, and GRPCAddress is required and must be a host:port.
func (a *Auth) Validate() error {
	return validate.Validate("",
		validate.Nested("", &a.Listener),
		validate.When(a.Listener.CertFile != "" && a.Listener.KeyFile == "",
			validate.Field("key", a.Listener.KeyFile, validate.Required[string]())),
		validate.When(a.Listener.KeyFile != "" && a.Listener.CertFile == "",
			validate.Field("cert", a.Listener.CertFile, validate.Required[string]())),
		validate.Field("publicUrl", a.PublicURL, validate.Required[string](), publicURL()),
		validate.Field("grpcAddress", a.GRPCAddress, validate.Required[string](), hostPort()),
	)
}

// publicURL checks that a string passes validatePublicURL. An empty string
// passes, so Required reports it alone.
func publicURL() validate.Check[string] {
	return func(s string) error {
		if s == "" {
			return nil
		}

		return validatePublicURL(s)
	}
}

// validatePublicURL accepts an https URL with a host, whose path is empty or
// a single slash, and that has no query, fragment, or user info.
func validatePublicURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return fmt.Errorf("%q must be an https URL", s)
	}

	if (u.Path != "" && u.Path != "/") || u.RawPath != "" {
		return fmt.Errorf("%q must have no path", s)
	}

	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("%q must have no query, fragment, or user info", s)
	}

	return nil
}
