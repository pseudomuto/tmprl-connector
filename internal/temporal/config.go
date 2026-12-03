package temporal

import (
	"errors"
	"fmt"
	"os"

	"github.com/pseudomuto/go/validate"
)

// TaskQueue is the task queue the control plane worker polls and every
// workflow starter targets.
const TaskQueue = "tmprl-controlplane"

type (
	// Config says how to reach a Temporal frontend (key temporal).
	Config struct {
		// HostPort is the frontend's host:port (key hostPort).
		HostPort string `yaml:"hostPort"`

		// Namespace is the Temporal namespace to use (key namespace).
		Namespace string `yaml:"namespace"`

		// TLS configures transport security (key tls).
		TLS TLSConfig `yaml:"tls"`

		// APIKeyFile is an optional file holding a Temporal Cloud API key
		// (key apiKeyFile). It requires TLS.
		APIKeyFile string `yaml:"apiKeyFile"`
	}

	// TLSConfig configures the connection's transport security (key tls).
	TLSConfig struct {
		// Enabled turns TLS on (key enabled). Every other field requires it.
		Enabled bool `yaml:"enabled"`

		// CAFile is an optional PEM bundle of root CAs that replaces the
		// system roots when verifying the server (key caFile).
		CAFile string `yaml:"caFile"`

		// CertFile is the client certificate for mTLS (key certFile). Set it
		// together with KeyFile.
		CertFile string `yaml:"certFile"`

		// KeyFile is the client certificate's private key (key keyFile).
		KeyFile string `yaml:"keyFile"`

		// ServerName overrides the name the server's certificate is
		// verified against (key serverName).
		ServerName string `yaml:"serverName"`
	}
)

// Validate checks c and reports every problem at once, as a validate.Errors
// whose paths are the YAML keys: hostPort and namespace are required, the
// tls.* fields and apiKeyFile need tls.enabled, certFile and keyFile are set
// together, apiKeyFile can't be combined with a cert pair, and every file
// named must exist.
func (c *Config) Validate() error {
	t := c.TLS

	return validate.Validate("",
		validate.Field("hostPort", c.HostPort, validate.Required[string]()),
		validate.Field("namespace", c.Namespace, validate.Required[string]()),
		validate.Field("apiKeyFile", c.APIKeyFile, fileExists()),
		validate.When(c.APIKeyFile != "" && !t.Enabled,
			validate.Field("apiKeyFile", c.APIKeyFile, requiresTLS())),
		validate.When(c.APIKeyFile != "" && (t.CertFile != "" || t.KeyFile != ""),
			validate.Field("apiKeyFile", c.APIKeyFile, errCombined())),
		validate.Group("tls",
			validate.Field("caFile", t.CAFile, fileExists()),
			validate.Field("certFile", t.CertFile, fileExists()),
			validate.Field("keyFile", t.KeyFile, fileExists()),
			validate.When(t.CertFile != "" && t.KeyFile == "",
				validate.Field("keyFile", t.KeyFile, validate.Required[string]())),
			validate.When(t.KeyFile != "" && t.CertFile == "",
				validate.Field("certFile", t.CertFile, validate.Required[string]())),
			validate.When(!t.Enabled,
				validate.Field("caFile", t.CAFile, requiresTLS()),
				validate.Field("certFile", t.CertFile, requiresTLS()),
				validate.Field("keyFile", t.KeyFile, requiresTLS()),
				validate.Field("serverName", t.ServerName, requiresTLS())),
		),
	)
}

// errCombined fails if a value is set, for an API key that was combined with
// a client certificate pair.
func errCombined() validate.Check[string] {
	return func(string) error {
		return errors.New("cannot be combined with tls.certFile and tls.keyFile")
	}
}

// requiresTLS fails if a value is set, for fields that only apply when TLS is
// enabled.
func requiresTLS() validate.Check[string] {
	return func(v string) error {
		if v != "" {
			return errors.New("requires tls.enabled")
		}

		return nil
	}
}

// fileExists fails if a non-empty path doesn't name an existing file.
func fileExists() validate.Check[string] {
	return func(path string) error {
		if path == "" {
			return nil
		}

		if _, err := os.Stat(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("file not found: %s", path)
			}

			return fmt.Errorf("failed to stat file %s: %w", path, err)
		}

		return nil
	}
}
