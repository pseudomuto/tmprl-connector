package auth

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/authhttp"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/internal/roots"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// DefaultURL is the kind control plane's auth endpoint, the CLI's
	// default --url.
	DefaultURL = "https://localhost:18444"

	httpTimeout      = 30 * time.Second
	maxDiscoveryBody = 64 << 10
	maxRedirects     = 10 // net/http's default
)

// HTTPClient returns the client ctl talks to the auth endpoint and Dex with:
// the system roots plus, when caFile is set, the PEM certificates in it. It
// refuses to follow a redirect to anything but https, so a redirect can't send
// a refresh token or authorization code over plaintext.
func HTTPClient(caFile string) (*http.Client, error) {
	pool, err := roots.Pool(caFile)
	if err != nil {
		return nil, err
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}

	return &http.Client{Transport: transport, Timeout: httpTimeout, CheckRedirect: httpsRedirectsOnly}, nil
}

// Discover fetches the discovery document from the control plane's auth
// endpoint at baseURL, which must be an https URL without user info, query,
// or fragment, the same shape identity.ValidateIssuerURL requires of an
// issuer. The result has an https issuer and a host:port gRPC address.
func Discover(ctx context.Context, client *http.Client, baseURL string) (authhttp.Discovery, error) {
	var doc authhttp.Discovery

	u, err := url.Parse(baseURL)
	if err != nil {
		// Neither the raw URL nor the parse error (a *url.Error quotes the
		// URL, and its cause can quote part of it) is included: either could
		// echo a password from the user info.
		return doc, errors.New("control plane URL must be an https URL, and it couldn't be parsed")
	}
	if u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		// Redacted, so a password in the user info isn't echoed.
		return doc, fmt.Errorf(
			"control plane URL %q must be an https URL without user info, query, or fragment", u.Redacted(),
		)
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

// httpsRedirectsOnly is an http.Client CheckRedirect that refuses redirects
// to anything but https, and otherwise keeps the default limit of 10.
func httpsRedirectsOnly(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" {
		return fmt.Errorf("refusing redirect to non-https URL %s", req.URL.Redacted())
	}
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	return nil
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
