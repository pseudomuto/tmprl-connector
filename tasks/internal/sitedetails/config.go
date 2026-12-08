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

	"github.com/pseudomuto/tmprl-connector/internal/taskruntime"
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

	if _, ok, err := cfg.token(taskruntime.FileToken); err != nil {
		return Config{}, err
	} else if ok && !cfg.TLS {
		return Config{}, errors.New("a bearer token needs TLS, but TLS is off")
	}
	if !cfg.TLS {
		// Without TLS, Dial never reads these, so a Site that shares them
		// expects something the connection wouldn't do.
		for _, name := range []string{taskruntime.FileTLSCert, taskruntime.FileTLSKey, taskruntime.FileCA} {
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
			return Config{}, fmt.Errorf("%s must be an http or https URL", taskruntime.EnvPrometheusURL)
		}
	}
	if _, ok, err := cfg.token(taskruntime.FilePromToken); err != nil {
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
