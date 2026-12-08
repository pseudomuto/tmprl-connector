package temporal

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/go-logr/logr"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	tlog "go.temporal.io/sdk/log"
)

// ClientOptions turns cfg into Temporal client options: TLS (with the CA
// bundle and server name if set), mTLS credentials for a certificate pair or
// API key credentials for an API key file, and logger as the SDK's logger. It
// reads the files cfg names, and fails if one can't be read or parsed, or if
// the API key file is empty. It also rejects credentials (a certificate pair
// or an API key file) without tls.enabled, and an API key file combined with
// a certificate pair.
func ClientOptions(cfg Config, logger logr.Logger) (client.Options, error) {
	hasCert := cfg.TLS.CertFile != "" || cfg.TLS.KeyFile != ""
	if (hasCert || cfg.APIKeyFile != "") && !cfg.TLS.Enabled {
		return client.Options{}, errors.New("client credentials: requires tls.enabled")
	}

	if hasCert && cfg.APIKeyFile != "" {
		return client.Options{}, errors.New("apiKeyFile cannot be combined with tls.certFile and tls.keyFile")
	}

	opts := client.Options{
		HostPort:  cfg.HostPort,
		Namespace: cfg.Namespace,
		Logger:    tlog.NewStructuredLogger(slog.New(logr.ToSlogHandler(logger))),
	}

	if cfg.TLS.Enabled {
		tlsCfg, err := tlsConfig(cfg.TLS)
		if err != nil {
			return client.Options{}, err
		}

		opts.ConnectionOptions.TLS = tlsCfg
	}

	switch {
	case cfg.TLS.CertFile != "" && cfg.TLS.KeyFile != "":
		cert, err := tls.LoadX509KeyPair(cfg.TLS.CertFile, cfg.TLS.KeyFile)
		if err != nil {
			return client.Options{}, fmt.Errorf("loading Temporal client certificate: %w", err)
		}

		opts.Credentials = client.NewMTLSCredentials(cert)
	case cfg.APIKeyFile != "":
		raw, err := os.ReadFile(cfg.APIKeyFile)
		if err != nil {
			return client.Options{}, fmt.Errorf("reading Temporal API key: %w", err)
		}

		key := strings.TrimSpace(string(raw))
		if key == "" {
			return client.Options{}, fmt.Errorf("API key file %s is empty", cfg.APIKeyFile)
		}

		opts.Credentials = client.NewAPIKeyStaticCredentials(key)
	}

	return opts, nil
}

// NewClient returns a Temporal client for cfg. It's lazy: nothing connects
// until the first call, so a Temporal outage never stops a process from
// starting. The caller closes it.
func NewClient(cfg Config, logger logr.Logger) (client.Client, error) {
	opts, err := ClientOptions(cfg, logger)
	if err != nil {
		return nil, fmt.Errorf("creating Temporal client for %s: %w", cfg.HostPort, err)
	}

	c, err := client.NewLazyClient(opts)
	if err != nil {
		return nil, fmt.Errorf("creating Temporal client for %s: %w", cfg.HostPort, err)
	}

	return c, nil
}

// StartOptions returns the options every workflow start uses: workflow ID id,
// on TaskQueue. Starting a workflow that's already running joins it
// (USE_EXISTING), so callers can start-or-reach a workflow without first
// checking whether it runs. An ID whose workflow has ended (completed,
// failed, or terminated on deploy, since workflows aren't versioned) can be
// started again (ALLOW_DUPLICATE).
func StartOptions(id string) client.StartWorkflowOptions {
	return client.StartWorkflowOptions{
		ID:                       id,
		TaskQueue:                TaskQueue,
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}
}

// tlsConfig builds the connection's TLS config. With no CA bundle, RootCAs
// stays nil so the system roots apply.
func tlsConfig(cfg TLSConfig) (*tls.Config, error) {
	out := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: cfg.ServerName}

	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("reading Temporal CA bundle: %w", err)
		}

		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("CA bundle %s has no PEM certificates", cfg.CAFile)
		}

		out.RootCAs = pool
	}

	return out, nil
}
