package dex

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"

	dexapi "github.com/dexidp/dex/api/v2"
	"golang.org/x/mod/semver"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// MinVersion is the oldest Dex this package supports. Earlier versions let
// token exchange bypass a client's allowedConnectors.
const MinVersion = "v2.46.1"

// ErrUnsupportedVersion means Dex reported a version older than MinVersion,
// a pre-release, or something that isn't a version at all.
var ErrUnsupportedVersion = errors.New("unsupported Dex version")

type (
	// Config says how to reach Dex's gRPC API and how to vet issuers.
	Config struct {
		// Addr is the host:port of Dex's gRPC API.
		Addr string

		// Issuer is Dex's issuer URL. Connectors' redirectURI is Issuer +
		// "/callback". No connector's issuer may be on its host.
		Issuer string

		// WebURL is Dex's in-cluster web endpoint (the control plane's
		// dex.webUrl). No connector's issuer may be on its host either,
		// even one in AllowedPrivateHosts, so Dex is never federated to
		// itself.
		WebURL string

		// CAFile verifies Dex's API serving certificate.
		CAFile string

		// CertFile and KeyFile are the client certificate, from the CA
		// dedicated to Dex's API.
		CertFile string
		KeyFile  string

		// AllowedPrivateHosts are issuer hosts (exact, ignoring case) that
		// may resolve to internal addresses, e.g. an in-cluster identity
		// provider.
		AllowedPrivateHosts []string

		// Resolver resolves issuer hosts. Nil means net.DefaultResolver.
		Resolver Resolver

		// IgnoredConnectors are connector IDs in Dex that aren't the
		// control plane's, e.g. Dex's placeholder "local" connector, and are
		// skipped when loading registrations. There's no default, so any
		// other connector Dex has fails the load. None may look like an
		// account's connector ID, or a typo could hide a real one.
		IgnoredConnectors []string
	}

	// Client manages accounts' connectors and clients in Dex.
	//
	// Writes keep an account's client consistent with its connectors: a new
	// connector is created before the client allows it, and a deleted one is
	// removed from the client before it's deleted, so the client never
	// allows a connector that doesn't exist. A client never has an empty
	// allowedConnectors (Dex reads that as "every connector"): the account's
	// last connector takes the client with it.
	//
	// Dex has no compare-and-swap, and updating a client replaces its whole
	// list, so callers must serialize writes for the same account (the
	// control plane holds a per-account lock); two concurrent writes could
	// otherwise lose one's change to the list.
	Client struct {
		api  dexapi.DexClient
		conn *grpc.ClientConn
		cfg  Config

		// brokerHosts are the hosts of cfg.Issuer and cfg.WebURL, which no
		// connector's issuer may use.
		brokerHosts []string
	}
)

// Dial connects to Dex's gRPC API over mTLS (TLS 1.3 or later) and checks
// its version, failing with ErrUnsupportedVersion if it's older than
// MinVersion. cfg.Issuer and cfg.WebURL must both be URLs with a host, since
// connectors are checked against them.
func Dial(ctx context.Context, cfg Config) (*Client, error) {
	if _, err := urlHost(cfg.Issuer); err != nil {
		return nil, fmt.Errorf("dex issuer: %w", err)
	}
	if _, err := urlHost(cfg.WebURL); err != nil {
		return nil, fmt.Errorf("dex web URL: %w", err)
	}
	for _, id := range cfg.IgnoredConnectors {
		if _, ok := AccountFromConnectorID(id); ok {
			return nil, fmt.Errorf("ignored connector %q looks like an account's connector ID", id)
		}
	}

	tlsCfg, err := clientTLSConfig(cfg)
	if err != nil {
		return nil, err
	}

	conn, err := grpc.NewClient(cfg.Addr, grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)))
	if err != nil {
		return nil, fmt.Errorf("connecting to Dex's API at %s: %w", cfg.Addr, err)
	}

	c := newClient(dexapi.NewDexClient(conn), cfg)
	c.conn = conn

	resp, err := c.api.GetVersion(ctx, &dexapi.VersionReq{})
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("getting Dex's version: %w", err)
	}

	if err := CheckVersion(resp.GetServer()); err != nil {
		_ = conn.Close()
		return nil, err
	}

	return c, nil
}

// CheckVersion fails with ErrUnsupportedVersion unless server is a release
// version (vX.Y.Z) of at least MinVersion. Pre-releases fail too, since they
// may predate a fix their version number implies.
func CheckVersion(server string) error {
	if !semver.IsValid(server) || semver.Canonical(server) != server || semver.Prerelease(server) != "" {
		return fmt.Errorf("%w: %q isn't a release version", ErrUnsupportedVersion, server)
	}

	if semver.Compare(server, MinVersion) < 0 {
		return fmt.Errorf("%w: %s is older than %s", ErrUnsupportedVersion, server, MinVersion)
	}

	return nil
}

// Close closes the connection to Dex.
func (c *Client) Close() error {
	if c.conn == nil {
		return nil
	}

	return c.conn.Close()
}

// newClient wraps api, filling in cfg's defaults.
func newClient(api dexapi.DexClient, cfg Config) *Client {
	if cfg.Resolver == nil {
		cfg.Resolver = net.DefaultResolver
	}

	// Dial has checked both URLs; a test's client may leave them unset, and
	// then has nothing to compare.
	var hosts []string
	for _, raw := range []string{cfg.Issuer, cfg.WebURL} {
		if host, err := urlHost(raw); err == nil {
			hosts = append(hosts, host)
		}
	}

	return &Client{api: api, cfg: cfg, brokerHosts: hosts}
}

// clientTLSConfig loads cfg's client certificate and the CA that verifies
// Dex's API.
func clientTLSConfig(cfg Config) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("loading Dex API client certificate: %w", err)
	}

	caPEM, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("reading Dex API CA file: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("dex API CA file %s holds no PEM certificates", cfg.CAFile)
	}

	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      roots,
		MinVersion:   tls.VersionTLS13,
	}, nil
}

// urlHost returns raw's hostname, failing if raw isn't a URL with one.
func urlHost(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("must be a URL")
	}
	if u.Hostname() == "" {
		return "", errors.New("must be a URL with a host")
	}

	return u.Hostname(), nil
}
