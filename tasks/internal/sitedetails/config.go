package sitedetails

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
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

	if _, ok, err := cfg.token(fileToken); err != nil {
		return Config{}, err
	} else if ok && !cfg.TLS {
		return Config{}, errors.New("a bearer token needs TLS, but TLS is off")
	}
	if !cfg.TLS {
		// Without TLS, Dial never reads these, so a Site that shares them
		// expects something the connection wouldn't do.
		for _, name := range []string{fileTLSCert, fileTLSKey, fileCA} {
			if _, ok, err := cfg.read(name); err != nil {
				return Config{}, err
			} else if ok {
				return Config{}, fmt.Errorf("%s is set, but TLS is off", name)
			}
		}
	}
	if cfg.PrometheusURL != "" {
		u, err := url.Parse(cfg.PrometheusURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return Config{}, fmt.Errorf("%s must be an http or https URL", envPromURL)
		}
	}
	if _, ok, err := cfg.token(filePromToken); err != nil {
		return Config{}, err
	} else if ok && !strings.HasPrefix(cfg.PrometheusURL, "https://") {
		return Config{}, errors.New("a Prometheus token needs an https Prometheus URL")
	}
	return cfg, nil
}

// read returns the contents of name in the credentials directory and
// whether it's there. A file that's absent is not an error; one that can't be
// read is. Contents are never logged.
func (c Config) read(name string) ([]byte, bool, error) {
	if c.CredentialsDir == "" {
		return nil, false, nil
	}
	b, err := os.ReadFile(filepath.Join(c.CredentialsDir, name))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("reading %s: %w", name, err)
	}
	return b, true, nil
}

// token returns the trimmed bearer token in name and whether it's there. A
// file with no token in it is an error, since sending an empty bearer would
// fail every call in a way that hides the cause.
func (c Config) token(name string) (string, bool, error) {
	b, ok, err := c.read(name)
	if err != nil || !ok {
		return "", false, err
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", false, fmt.Errorf("%s is empty", name)
	}
	return tok, true, nil
}
