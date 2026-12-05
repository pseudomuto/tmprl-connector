package sitedetails

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	envHostPort   = "TMPRL_TEMPORAL_HOST_PORT"
	envServerName = "TMPRL_TEMPORAL_SERVER_NAME"
	envTLS        = "TMPRL_TEMPORAL_TLS"
	envCredsDir   = "TMPRL_TEMPORAL_CREDENTIALS_DIR"
	envPromURL    = "TMPRL_PROMETHEUS_URL"
	envPromSel    = "TMPRL_PROMETHEUS_SELECTOR"

	fileToken     = "token"
	fileTLSCert   = "tls.crt"
	fileTLSKey    = "tls.key"
	fileCA        = "ca.crt"
	filePromToken = "prometheus-token"
	filePromCA    = "prometheus-ca.crt"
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
// it: a host port is required, TLS must be "true" or "false", a bearer token
// needs TLS, and a Prometheus token needs an https Prometheus URL. The
// credential files are only checked for presence here.
func ConfigFromEnv(getenv func(string) string, window time.Duration) (Config, error) {
	cfg := Config{
		HostPort:           getenv(envHostPort),
		ServerName:         getenv(envServerName),
		CredentialsDir:     getenv(envCredsDir),
		PrometheusURL:      getenv(envPromURL),
		PrometheusSelector: getenv(envPromSel),
		Window:             window,
	}
	if cfg.HostPort == "" {
		return Config{}, fmt.Errorf("%s isn't set", envHostPort)
	}

	switch v := getenv(envTLS); v {
	case "true":
		cfg.TLS = true
	case "false":
	default:
		return Config{}, fmt.Errorf("%s must be true or false, got %q", envTLS, v)
	}

	if cfg.has(fileToken) && !cfg.TLS {
		return Config{}, errors.New("a bearer token needs TLS, but TLS is off")
	}
	if cfg.has(filePromToken) && !strings.HasPrefix(cfg.PrometheusURL, "https://") {
		return Config{}, errors.New("a Prometheus token needs an https Prometheus URL")
	}
	return cfg, nil
}

// has reports whether the credentials directory holds name.
func (c Config) has(name string) bool {
	if c.CredentialsDir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(c.CredentialsDir, name))
	return err == nil
}

// read returns the contents of name in the credentials directory, or nil
// when the file isn't there. Contents are never logged.
func (c Config) read(name string) ([]byte, error) {
	if !c.has(name) {
		return nil, nil
	}
	b, err := os.ReadFile(filepath.Join(c.CredentialsDir, name))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", name, err)
	}
	return b, nil
}
