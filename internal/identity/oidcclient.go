package identity

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

const (
	// defaultOIDCHTTPTimeout bounds each discovery and JWKS fetch, so a slow
	// identity provider can't hold up RPCs indefinitely.
	defaultOIDCHTTPTimeout = 10 * time.Second

	// oidcDialTimeout and oidcDialKeepAlive match http.DefaultTransport's
	// dialer.
	oidcDialTimeout   = 30 * time.Second
	oidcDialKeepAlive = 30 * time.Second

	// maxOIDCRedirects matches net/http's default redirect limit.
	maxOIDCRedirects = 10
)

var (
	// ErrForbiddenDestination means an OIDC fetch was refused because the
	// address it resolved to is loopback, private, link-local, CGNAT,
	// unspecified, or multicast, and its host isn't in
	// OIDCClientConfig.AllowedPrivateHosts.
	ErrForbiddenDestination = errors.New("destination address is internal and its host isn't allowlisted")

	// cgnat is the shared address space of RFC 6598 (100.64.0.0/10), which
	// netip doesn't treat as private.
	cgnat = netip.MustParsePrefix("100.64.0.0/10")
)

type (
	// OIDCClientConfig configures NewOIDCHTTPClient.
	OIDCClientConfig struct {
		// RootCAs verifies identity providers' TLS certificates. Nil means
		// the system roots.
		RootCAs *x509.CertPool

		// AllowedPrivateHosts are hostnames (or IP literals), matched
		// exactly but ignoring case, that may resolve to internal
		// addresses, e.g. an in-cluster identity provider. Every other host
		// must resolve to a public address.
		AllowedPrivateHosts []string

		// Timeout bounds each request. Zero means 10 seconds.
		Timeout time.Duration
	}

	// httpsOnly refuses any request that isn't https before it's sent.
	httpsOnly struct {
		next http.RoundTripper
	}
)

// NewOIDCHTTPClient returns an HTTP client for fetching identity providers'
// discovery documents and keys. Anyone who can register an issuer chooses
// the URLs it fetches, so it refuses to reach the control plane's own
// network: every connection's resolved address is checked when it's dialed
// (so DNS can't point a public name at an internal address), and loopback,
// private (RFC 1918 and fc00::/7), link-local, CGNAT (100.64.0.0/10),
// unspecified, and multicast addresses are refused with
// ErrForbiddenDestination unless the host is in cfg.AllowedPrivateHosts. It
// only sends https requests and only follows redirects to https URLs.
//
// It never uses a proxy, including one set in the environment (HTTPS_PROXY):
// through a proxy the check would only see the proxy's address, so an
// allowlisted proxy would reach any destination. Fetches always dial the
// identity provider directly.
func NewOIDCHTTPClient(cfg OIDCClientConfig) *http.Client {
	allowed := make(map[string]bool, len(cfg.AllowedPrivateHosts))
	for _, h := range cfg.AllowedPrivateHosts {
		allowed[strings.ToLower(h)] = true
	}

	open := &net.Dialer{Timeout: oidcDialTimeout, KeepAlive: oidcDialKeepAlive}
	guarded := &net.Dialer{Timeout: oidcDialTimeout, KeepAlive: oidcDialKeepAlive, Control: refuseInternal}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: cfg.RootCAs}
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		// addr is the host as the URL named it, before it's resolved; the
		// guarded dialer checks each address it resolves to.
		host, _, err := net.SplitHostPort(addr)
		if err == nil && allowed[strings.ToLower(host)] {
			return open.DialContext(ctx, network, addr)
		}
		return guarded.DialContext(ctx, network, addr)
	}

	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = defaultOIDCHTTPTimeout
	}

	return &http.Client{
		Transport: httpsOnly{next: transport},
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return fmt.Errorf("refusing redirect to non-https URL %s", req.URL.Redacted())
			}
			if len(via) >= maxOIDCRedirects {
				return fmt.Errorf("stopped after %d redirects", maxOIDCRedirects)
			}
			return nil
		},
	}
}

// IsInternalAddr reports whether ip is an address no OIDC fetch may reach:
// loopback, private, link-local, CGNAT (100.64.0.0/10), unspecified, or
// multicast. An IPv4 address mapped into IPv6 is judged as IPv4. It's the
// same check NewOIDCHTTPClient's dialer applies, exported so a URL can be
// vetted before something else (such as Dex) fetches it.
func IsInternalAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || cgnat.Contains(ip)
}

// RoundTrip sends req if it's https.
func (h httpsOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" {
		return nil, fmt.Errorf("refusing non-https request to %s", req.URL.Redacted())
	}
	return h.next.RoundTrip(req)
}

// refuseInternal is a net.Dialer Control func: it runs after the address is
// resolved and before connecting, and fails for internal addresses.
func refuseInternal(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("parsing dial address %q: %w", address, err)
	}

	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("parsing dial address %q: %w", address, err)
	}

	if IsInternalAddr(ip) {
		return fmt.Errorf("connecting to %s: %w", ip.Unmap(), ErrForbiddenDestination)
	}

	return nil
}
