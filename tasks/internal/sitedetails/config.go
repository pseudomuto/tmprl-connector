package sitedetails

import (
	"fmt"
	"net/url"
	"time"

	"github.com/pseudomuto/tmprl-connector/internal/taskruntime"
	"github.com/pseudomuto/tmprl-connector/internal/temporalconn"
)

const (
	// minWindow and maxWindow bound the window, as the kind's params do.
	minWindow = time.Hour
	maxWindow = 30 * 24 * time.Hour
)

// Config is where to reach the cluster and its Prometheus. The operator sets
// all of it through the environment; nothing here comes from args.
type Config struct {
	// HostPort is the frontend's address.
	HostPort string
	// ServerName is the name to verify the frontend's certificate against;
	// empty means the host of HostPort.
	ServerName string
	// TLS is whether to connect to the frontend over TLS.
	TLS bool
	// CredentialsDir holds the files Dial reads (tls.crt, tls.key, ca.crt,
	// token, prometheus-token, prometheus-ca.crt), each optional. It's empty
	// when the operator mounts no copy.
	CredentialsDir string
	// PrometheusURL is the Prometheus base URL; empty means none.
	PrometheusURL string
	// PrometheusSelector narrows the metric series, in PromQL selector form.
	PrometheusSelector string
	// Window is how far back throughput is measured.
	Window time.Duration
}

// ConfigFromEnv reads a Config from the operator's environment and checks
// it: a host port is required, TLS must be "true" or "false", a bearer
// token or any of the frontend's TLS files needs TLS, a Prometheus URL must
// be http or https (and https with a Prometheus token), and the window must
// be from 1h to 30 days, as the kind's params allow. The credential files
// are only checked for presence here.
func ConfigFromEnv(getenv func(string) string, window time.Duration) (Config, error) {
	if window < minWindow || window > maxWindow {
		return Config{}, fmt.Errorf("the window must be from %s to %s, got %s",
			formatWindow(minWindow), formatWindow(maxWindow), window)
	}

	cfg := Config{
		HostPort:           getenv(taskruntime.EnvTemporalHostPort),
		ServerName:         getenv(taskruntime.EnvTemporalServerName),
		CredentialsDir:     getenv(taskruntime.EnvTemporalCredsDir),
		PrometheusURL:      getenv(taskruntime.EnvPrometheusURL),
		PrometheusSelector: getenv(taskruntime.EnvPrometheusSelector),
		Window:             window,
	}
	if cfg.HostPort == "" {
		return Config{}, fmt.Errorf("%s isn't set", taskruntime.EnvTemporalHostPort)
	}

	switch v := getenv(taskruntime.EnvTemporalTLS); v {
	case "true":
		cfg.TLS = true
	case "false":
	default:
		return Config{}, fmt.Errorf("%s must be true or false, got %q", taskruntime.EnvTemporalTLS, v)
	}

	if cfg.PrometheusURL != "" {
		u, err := url.Parse(cfg.PrometheusURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return Config{}, fmt.Errorf("%s must be an http or https URL", taskruntime.EnvPrometheusURL)
		}
	}
	if err := cfg.conn().Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// conn is where Dial connects, with the credentials read from
// CredentialsDir.
func (c Config) conn() temporalconn.Config {
	return temporalconn.Config{
		HostPort:      c.HostPort,
		ServerName:    c.ServerName,
		TLS:           c.TLS,
		PrometheusURL: c.PrometheusURL,
		Credentials:   temporalconn.DirCredentials(c.CredentialsDir),
	}
}
