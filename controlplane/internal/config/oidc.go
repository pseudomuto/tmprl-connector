package config

import "github.com/pseudomuto/go/validate"

// OIDC configures how the control plane fetches OpenID Connect providers'
// discovery documents and keys (key oidc). The providers themselves live in
// the database, not in the config file.
type OIDC struct {
	// CAFile is an optional PEM bundle of extra root CAs, on top of the
	// system roots, to trust when fetching providers' discovery documents and
	// keys, for identity providers behind a private CA (key caFile).
	CAFile string `yaml:"caFile"`
}

// Validate checks o and reports every problem at once, as a validate.Errors
// whose paths are the YAML keys: CAFile must exist if set.
func (o *OIDC) Validate() error {
	return validate.Validate("",
		validate.Field("caFile", o.CAFile, fileExists()),
	)
}
