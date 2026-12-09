package config

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/pseudomuto/go/validate"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/serde"
	"github.com/pseudomuto/tmprl-connector/internal/temporal"
)

const (
	// DefaultHealthAddr is the health listener's address when the file
	// doesn't set one. It listens on every interface because kubelet probes
	// reach the pod by its IP, never its loopback, and on 8081, the port the
	// chart probes.
	DefaultHealthAddr = ":8081"

	// StopTimeout bounds stopping the app, including draining in-flight work.
	// The API server's drain (shutdownTimeout) must be shorter, so a full
	// drain leaves the other stop hooks time, and the pod's termination grace
	// period must be longer, or the kubelet kills the process before the stop
	// hooks finish.
	StopTimeout = 30 * time.Second
)

// Config is the control plane's configuration.
type Config struct {
	// Listener is the API server's listener. Its keys (addr, key, cert)
	// sit at the top level of the file rather than under a key of their
	// own.
	Listener Listener `yaml:",inline"`

	// DatabaseURL is the Postgres connection URL for the control plane's
	// records (key databaseUrl). It defaults to $DATABASE_URL (see Default).
	DatabaseURL string `yaml:"databaseUrl"`

	// Health is the health check listener (key health). Its Addr defaults
	// to DefaultHealthAddr (see Default).
	Health Listener `yaml:"health"`

	// Auth is the auth listener, which serves the login discovery document
	// and proxies logins to Dex (key auth). It's required.
	Auth Auth `yaml:"auth"`

	// OIDC configures how Dex's discovery document and keys are fetched, and
	// which in-cluster issuers connectors may name (key oidc).
	OIDC OIDC `yaml:"oidc"`

	// Dex says how to reach the Dex broker, which signs users' ID tokens and
	// holds their identity providers (key dex). It's required.
	Dex Dex `yaml:"dex"`

	// Temporal says how to reach the Temporal frontend the server starts and
	// ends site workflows through (key temporal). It's required. The server
	// is only a client: the worker command runs the workflows.
	Temporal temporal.Config `yaml:"temporal"`

	// DenylistFile optionally lists identities issuance must refuse, one per
	// line (see identity.Denylist for the format; key denylistFile).
	DenylistFile string `yaml:"denylistFile"`

	// IssuingCA is the issuing CA for sites' first certificates. Nil (no
	// issuingCA key) means sites.v1.SitesService isn't served.
	IssuingCA *IssuingCA `yaml:"issuingCA"`

	// Tasks configures the task kinds global admins can create (key tasks).
	// Leave it out and no kind is available.
	Tasks Tasks `yaml:"tasks"`

	// TrustReloadInterval is how often the identity providers (from Dex) and
	// the denylist file are reloaded. Zero means the server's default, 10
	// seconds (key trustReloadInterval, e.g. 1m).
	TrustReloadInterval time.Duration `yaml:"trustReloadInterval"`

	// ShutdownTimeout bounds the API server's graceful shutdown. Zero means
	// the server's default, 25 seconds. It must be under StopTimeout (key
	// shutdownTimeout, e.g. 20s).
	ShutdownTimeout time.Duration `yaml:"shutdownTimeout"`
}

// Load reads a Config from the YAML document in r. serde.Unmarshal calls
// Config.Default and then Config.Validate on it, so Load never returns an
// invalid Config: a validation failure wraps a validate.Errors listing every
// problem.
func Load(r io.Reader) (*Config, error) {
	return serde.Unmarshal[Config](r)
}

// LoadFile reads a Config from the YAML file at path. If the file can't be
// opened, the error names path and wraps the cause (e.g. fs.ErrNotExist).
func LoadFile(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("failed to open config file %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	return Load(f)
}

// Default fills in what the file may leave out: Health.Addr becomes
// DefaultHealthAddr, and DatabaseURL becomes $DATABASE_URL, when they're
// empty. The environment fallback keeps the URL's password out of the file,
// so the file can be a ConfigMap while the URL stays in a Secret. It
// implements serde.Defaulter.
func (c *Config) Default() {
	if c.Health.Addr == "" {
		c.Health.Addr = DefaultHealthAddr
	}

	if c.DatabaseURL == "" {
		c.DatabaseURL = os.Getenv("DATABASE_URL")
	}
}

// Validate checks c and reports every problem at once, as a validate.Errors:
// Listener, Health, Auth, OIDC, Dex, IssuingCA (when set), and Tasks must
// each pass their own Validate (as must Temporal), DatabaseURL is required,
// DenylistFile must exist if set, and the durations can't be negative.
//
// Paths are the YAML keys, so an error names what to fix in the file: the
// API listener's are top-level (addr, key, cert), like its keys, and the
// rest are nested under theirs (health.addr, oidc.caFile,
// issuingCA.caCert, ...). It implements serde.Validator, so a Config
// from Load has already passed it.
func (c *Config) Validate() error {
	return validate.Validate("",
		validate.Nested("", &c.Listener),
		validate.Nested("health", &c.Health),
		validate.Field("databaseUrl", c.DatabaseURL, validate.Required[string]()),
		validate.Nested("auth", &c.Auth),
		validate.Nested("oidc", &c.OIDC),
		validate.Nested("dex", &c.Dex),
		validate.Group("dex", validate.Field("issuer", c.Dex.Issuer, c.issuerMatchesAuth())),
		validate.Nested("temporal", &c.Temporal),
		validate.Field("denylistFile", c.DenylistFile, fileExists()),
		validate.When(c.IssuingCA != nil, validate.Nested("issuingCA", c.IssuingCA)),
		validate.Nested("tasks", &c.Tasks),
		validate.Field("trustReloadInterval", c.TrustReloadInterval, validate.GTE[time.Duration](0)),
		validate.Field("shutdownTimeout", c.ShutdownTimeout, validate.GTE[time.Duration](0), underStopTimeout()),
	)
}

// issuerMatchesAuth checks that the Dex issuer is the auth listener's public
// URL plus /auth, since the listener serves Dex's login under that path. It
// passes when either side is empty or malformed, which their own rules
// report, so one mistake isn't reported twice.
func (c *Config) issuerMatchesAuth() validate.Check[string] {
	return func(issuer string) error {
		if issuer == "" || identity.ValidateIssuerURL(issuer) != nil ||
			c.Auth.PublicURL == "" || validatePublicURL(c.Auth.PublicURL) != nil {
			return nil
		}

		want := c.Auth.PublicURL + "/auth"
		if issuer != want {
			return fmt.Errorf("must be auth.publicUrl + \"/auth\" (%s)", want)
		}

		return nil
	}
}

// underStopTimeout checks that the drain is shorter than StopTimeout. Zero
// passes: it means server.DefaultShutdownTimeout, which is under StopTimeout
// (a test pins that).
func underStopTimeout() validate.Check[time.Duration] {
	return func(d time.Duration) error {
		if d >= StopTimeout {
			return fmt.Errorf("must be under the %s stop budget", StopTimeout)
		}

		return nil
	}
}
