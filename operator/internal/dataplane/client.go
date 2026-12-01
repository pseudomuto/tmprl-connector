package dataplane

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/certificates/v1"
	"github.com/pseudomuto/tmprl-connector/dataplane/api/status/v1"
)

// DefaultCallTimeout is how long a call to the data plane may take.
const DefaultCallTimeout = 10 * time.Second

type (
	// Client calls the data plane on behalf of sites. It keeps one
	// connection per site, presenting that site's certificate, and replaces
	// it when the site's credentials change. It's safe for concurrent use.
	Client struct {
		// CallTimeout bounds each call to the data plane, so one that accepts
		// a connection but never answers can't stall the caller. NewClient
		// sets it to DefaultCallTimeout.
		CallTimeout time.Duration

		addr    string
		rootCAs *x509.CertPool

		mu    sync.Mutex
		conns map[string]siteConn
	}

	// siteConn is a site's connection and the credentials it presents.
	siteConn struct {
		conn    *grpc.ClientConn
		version string
		serial  string
	}
)

// NewClient returns a client for the data plane at addr (host:port). The
// server's certificate must chain to rootCAs, or to the system roots when
// rootCAs is nil.
func NewClient(addr string, rootCAs *x509.CertPool) *Client {
	return &Client{CallTimeout: DefaultCallTimeout, addr: addr, rootCAs: rootCAs, conns: make(map[string]siteConn)}
}

// Close closes every connection.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	var errs []error
	for site, sc := range c.conns {
		errs = append(errs, sc.conn.Close())
		delete(c.conns, site)
	}

	return errors.Join(errs...)
}

// Heartbeat reports that site's operator is alive, presenting creds. The
// error is the data plane's gRPC status error.
func (c *Client) Heartbeat(ctx context.Context, site string, creds *Credentials, operatorVersion string) error {
	conn, err := c.conn(site, creds)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, c.CallTimeout)
	defer cancel()

	_, err = status.NewStatusServiceClient(conn).Heartbeat(ctx,
		status.HeartbeatRequest_builder{OperatorVersion: &operatorVersion}.Build())
	return err
}

// Renew gets a new certificate for site with a new P-256 key, presenting
// creds, and returns the new credentials. The data plane keeps the identity;
// only the key and validity change.
func (c *Client) Renew(ctx context.Context, site string, creds *Credentials) (*Credentials, error) {
	conn, err := c.conn(site, creds)
	if err != nil {
		return nil, err
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generating a key: %w", err)
	}

	csrDER, err := x509.CreateCertificateRequest(rand.Reader,
		&x509.CertificateRequest{Subject: pkix.Name{CommonName: creds.SiteID}}, key)
	if err != nil {
		return nil, fmt.Errorf("creating a CSR: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, c.CallTimeout)
	defer cancel()

	resp, err := certificates.NewCertificatesServiceClient(conn).Renew(ctx, certificates.RenewRequest_builder{
		Csr: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER}),
	}.Build())
	if err != nil {
		return nil, err
	}

	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("encoding the new key: %w", err)
	}

	renewed, err := ParseCredentials(resp.GetCertificate().GetChain(),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), "")
	if err != nil {
		return nil, fmt.Errorf("reading the renewed certificate: %w", err)
	}

	return renewed, nil
}

// conn returns site's connection, replacing it if creds differ from the ones
// it presents.
func (c *Client) conn(site string, creds *Credentials) (*grpc.ClientConn, error) {
	serial := creds.Certificate.Leaf.SerialNumber.Text(16)

	c.mu.Lock()
	defer c.mu.Unlock()

	if sc, ok := c.conns[site]; ok {
		if sc.version == creds.Version && sc.serial == serial {
			return sc.conn, nil
		}
		_ = sc.conn.Close()
		delete(c.conns, site)
	}

	tlsCfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		RootCAs:      c.rootCAs,
		Certificates: []tls.Certificate{creds.Certificate},
	}
	conn, err := grpc.NewClient(c.addr, grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)))
	if err != nil {
		return nil, fmt.Errorf("connecting to the data plane at %s: %w", c.addr, err)
	}

	c.conns[site] = siteConn{conn: conn, version: creds.Version, serial: serial}
	return conn, nil
}
