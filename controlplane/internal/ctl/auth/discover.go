package auth

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/authhttp"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// DefaultURL is the kind control plane's auth endpoint, the CLI's
	// default --url.
	DefaultURL = "https://localhost:18444"

	httpTimeout      = 30 * time.Second
	maxDiscoveryBody = 64 << 10
)

// HTTPClient returns the client ctl talks to the auth endpoint and Dex with:
// the system roots plus, when caFile is set, the PEM certificates in it.
func HTTPClient(caFile string) (*http.Client, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("loading the system root certificates: %w", err)
	}

	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("reading CA file: %w", err)
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("CA file %s has no PEM certificates", caFile)
		}
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}

	return &http.Client{Transport: transport, Timeout: httpTimeout}, nil
}

// Discover fetches the discovery document from the control plane's auth
// endpoint at baseURL, which must be https. The result has an https issuer
// and a host:port gRPC address.
func Discover(ctx context.Context, client *http.Client, baseURL string) (authhttp.Discovery, error) {
	var doc authhttp.Discovery

	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return doc, fmt.Errorf("control plane URL %q must be an https URL", baseURL)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.JoinPath(authhttp.DiscoveryPath).String(), nil)
	if err != nil {
		return doc, fmt.Errorf("building the discovery request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return doc, fmt.Errorf("fetching discovery document from %s: %w", baseURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return doc, fmt.Errorf("fetching discovery document from %s: %s", baseURL, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxDiscoveryBody)).Decode(&doc); err != nil {
		return doc, fmt.Errorf("decoding discovery document from %s: %w", baseURL, err)
	}

	if err := identity.ValidateIssuerURL(doc.Issuer); err != nil {
		return doc, fmt.Errorf("discovery document from %s: %w", baseURL, err)
	}
	if err := validateHostPort(doc.GRPCAddress); err != nil {
		return doc, fmt.Errorf("discovery document from %s: %w", baseURL, err)
	}

	return doc, nil
}

func validateHostPort(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return fmt.Errorf("grpcAddress %q must be host:port", addr)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("grpcAddress %q must be host:port", addr)
	}
	return nil
}
