package config

import "github.com/pseudomuto/go/validate"

// OIDC is where the control plane learns which OpenID Connect issuers'
// tokens to accept (key oidc).
type OIDC struct {
	// IssuersFile registers the issuers: an optional platform issuer for
	// global admins and one issuer per account (see identity.IssuerStore for
	// the format). Required (key issuersFile).
	IssuersFile string `yaml:"issuersFile"`

	// CAFile is an optional PEM bundle of extra root CAs, on top of the
	// system roots, to trust when fetching issuers' discovery documents and
	// keys, for identity providers behind a private CA (key caFile).
	CAFile string `yaml:"caFile"`
}

// Validate checks o and reports every problem at once, as a validate.Errors
// whose paths are the YAML keys: IssuersFile is required, and each file
// that's set must exist.
func (o *OIDC) Validate() error {
	return validate.Validate("",
		validate.Field("issuersFile", o.IssuersFile, validate.Required[string](), fileExists()),
		validate.Field("caFile", o.CAFile, fileExists()),
	)
}
