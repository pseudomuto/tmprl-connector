package temporalconn

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	promapi "github.com/prometheus/client_golang/api"
	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/pseudomuto/tmprl-connector/internal/taskruntime"
)

type (
	// Config is where to reach a site's Temporal frontend and Prometheus, and
	// the credentials to use.
	Config struct {
		// HostPort is the frontend's address.
		HostPort string
		// ServerName is the name to verify the frontend's certificate
		// against; empty means the host of HostPort.
		ServerName string
		// TLS is whether to connect to the frontend over TLS.
		TLS bool
		// PrometheusURL is the Prometheus base URL; empty means none.
		PrometheusURL string
		// Credentials holds the optional tls.crt, tls.key, ca.crt, token,
		// prometheus-token, and prometheus-ca.crt.
		Credentials Credentials
	}

	// bearer sends a token on every RPC; it refuses to go over plaintext.
	bearer struct{ token string }

	// bearerTransport adds the token to requests for one https host, and
	// fails any other request instead of sending the token there.
	bearerTransport struct {
		next  http.RoundTripper
		token string
		host  string
	}
)

// Frontend returns a connection to the frontend. It's lazy, so a bad address
// surfaces on the first call, not here. Proxy settings in the environment are
// ignored. A bearer token is refused without TLS.
func Frontend(c Config) (*grpc.ClientConn, error) {
	opts := []grpc.DialOption{grpc.WithNoProxy()}

	if c.TLS {
		tc, err := c.frontendTLS()
		if err != nil {
			return nil, err
		}
		opts = append(opts, grpc.WithTransportCredentials(credentials.NewTLS(tc)))
	} else {
		opts = append(opts, grpc.WithTransportCredentials(insecure.NewCredentials()))
	}

	token, ok, err := c.Credentials.token(taskruntime.FileToken)
	if err != nil {
		return nil, err
	}
	if ok {
		if !c.TLS {
			return nil, errors.New("a bearer token needs TLS, but TLS is off")
		}
		opts = append(opts, grpc.WithPerRPCCredentials(bearer{token: token}))
	}

	conn, err := grpc.NewClient(c.HostPort, opts...)
	if err != nil {
		return nil, fmt.Errorf("connecting to %s: %w", c.HostPort, err)
	}
	return conn, nil
}

// Prometheus returns a client for c.PrometheusURL, which must be set. Proxy
// settings in the environment are ignored, redirects aren't followed, and a
// Prometheus token is only ever sent to the configured https host.
func Prometheus(c Config) (promv1.API, error) {
	if c.PrometheusURL == "" {
		return nil, errors.New("no Prometheus URL is set")
	}

	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if err := c.rootCAs(taskruntime.FilePromCA, tc); err != nil {
		return nil, err
	}

	var rt http.RoundTripper = &http.Transport{
		Proxy:               nil,
		TLSClientConfig:     tc,
		TLSHandshakeTimeout: 10 * time.Second,
	}

	token, ok, err := c.Credentials.token(taskruntime.FilePromToken)
	if err != nil {
		return nil, err
	}
	if ok {
		u, err := url.Parse(c.PrometheusURL)
		if err != nil || u.Scheme != "https" {
			return nil, errors.New("a Prometheus token needs an https Prometheus URL")
		}
		rt = bearerTransport{next: rt, token: token, host: u.Host}
	}

	// Redirects aren't followed: the answer is only ever the configured
	// server's, and the token never goes anywhere else.
	hc := &http.Client{
		Transport:     rt,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	client, err := promapi.NewClient(promapi.Config{Address: c.PrometheusURL, Client: hc})
	if err != nil {
		return nil, fmt.Errorf("creating the Prometheus client: %w", err)
	}
	return promv1.NewAPI(client), nil
}

// Validate checks c without connecting: a bearer token, or any of the
// frontend's TLS files, needs TLS; a token can't be empty; a Prometheus URL
// must be http or https, and https with a Prometheus token. The certificate
// files' contents are only checked when connecting.
func (c Config) Validate() error {
	if _, ok, err := c.Credentials.token(taskruntime.FileToken); err != nil {
		return err
	} else if ok && !c.TLS {
		return errors.New("a bearer token needs TLS, but TLS is off")
	}
	if !c.TLS {
		// Without TLS these are never read, so a Site that shares them
		// expects something the connection wouldn't do.
		for _, name := range []string{taskruntime.FileTLSCert, taskruntime.FileTLSKey, taskruntime.FileCA} {
			if _, ok, err := c.Credentials.read(name); err != nil {
				return err
			} else if ok {
				return fmt.Errorf("%s is set, but TLS is off", name)
			}
		}
	}
	if c.PrometheusURL != "" {
		u, err := url.Parse(c.PrometheusURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return errors.New("the Prometheus URL must be an http or https URL")
		}
	}
	if _, ok, err := c.Credentials.token(taskruntime.FilePromToken); err != nil {
		return err
	} else if ok && !strings.HasPrefix(c.PrometheusURL, "https://") {
		return errors.New("a Prometheus token needs an https Prometheus URL")
	}
	return nil
}

func (b bearer) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + b.token}, nil
}

func (bearer) RequireTransportSecurity() bool { return true }

func (t bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != t.host {
		return nil, fmt.Errorf("refusing to send the Prometheus token to %s://%s", r.URL.Scheme, r.URL.Host)
	}
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+t.token)
	return t.next.RoundTrip(r)
}

func (c Config) frontendTLS() (*tls.Config, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.ServerName}
	if tc.ServerName == "" {
		host, _, err := net.SplitHostPort(c.HostPort)
		if err != nil {
			return nil, fmt.Errorf("parsing host port %q: %w", c.HostPort, err)
		}
		tc.ServerName = host
	}

	if err := c.rootCAs(taskruntime.FileCA, tc); err != nil {
		return nil, err
	}

	cert, haveCert, err := c.Credentials.read(taskruntime.FileTLSCert)
	if err != nil {
		return nil, err
	}
	key, haveKey, err := c.Credentials.read(taskruntime.FileTLSKey)
	if err != nil {
		return nil, err
	}
	switch {
	case haveCert && haveKey:
		pair, err := tls.X509KeyPair(cert, key)
		if err != nil {
			return nil, fmt.Errorf("loading %s and %s: %w", taskruntime.FileTLSCert, taskruntime.FileTLSKey, err)
		}
		tc.Certificates = []tls.Certificate{pair}
	case haveCert || haveKey:
		return nil, fmt.Errorf("%s and %s must be set together", taskruntime.FileTLSCert, taskruntime.FileTLSKey)
	}
	return tc, nil
}

// rootCAs sets tc.RootCAs from the credential name when it's set, else
// leaves the system pool in effect.
func (c Config) rootCAs(name string, tc *tls.Config) error {
	pem, ok, err := c.Credentials.read(name)
	if err != nil || !ok {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return fmt.Errorf("%s holds no PEM certificates", name)
	}
	tc.RootCAs = pool
	return nil
}
