package config

import (
	"time"

	"github.com/pseudomuto/go/validate"
)

// ServiceAccounts holds the issuing CA the control plane signs service
// accounts' first certificates with (key serviceAccounts). Leave it out of
// the file to not serve serviceaccounts.v1.ServiceAccountsService, so the CA
// key needn't be on the control plane at all.
type ServiceAccounts struct {
	// CACert and CAKey are the issuing CA's PEM certificate and private key
	// files. Both are required (keys caCert and caKey).
	CACert string `yaml:"caCert"`
	CAKey  string `yaml:"caKey"`

	// CertLifetime is how long issued certificates are valid, capped at the
	// issuing CA's expiry. Zero means the server's default, 24 hours (key
	// certLifetime, e.g. 12h).
	CertLifetime time.Duration `yaml:"certLifetime"`
}

// Validate checks s and reports every problem at once, as a validate.Errors
// whose paths are the YAML keys: CACert and CAKey are required and must
// exist, and CertLifetime can't be negative.
func (s *ServiceAccounts) Validate() error {
	return validate.Validate("",
		validate.Field("caCert", s.CACert, validate.Required[string](), fileExists()),
		validate.Field("caKey", s.CAKey, validate.Required[string](), fileExists()),
		validate.Field("certLifetime", s.CertLifetime, validate.GTE[time.Duration](0)),
	)
}
