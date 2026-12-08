package sitedetails

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"time"

	promapi "github.com/prometheus/client_golang/api"
	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"go.temporal.io/api/operatorservice/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/pseudomuto/tmprl-connector/internal/taskruntime"
)

type (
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

// Dial connects to the frontend and, when cfg.PrometheusURL is set, builds a
// Prometheus client. The gRPC connection is lazy, so a bad address surfaces
// on the first call, not here. Closing the returned Closer closes the
// connection. The Collector logs to slog.Default, and its Admin calls the
// server's AdminService over the frontend's connection.
//
// Targets come only from cfg, and proxy settings in the environment are
// ignored for both the gRPC and Prometheus connections.
func Dial(ctx context.Context, cfg Config) (*Collector, io.Closer, error) {
	opts := []grpc.DialOption{grpc.WithNoProxy()}

	if cfg.TLS {
		tc, err := frontendTLS(cfg)
		if err != nil {
			return nil, nil, err
		}
		opts = append(opts, grpc.WithTransportCredentials(credentials.NewTLS(tc)))
	} else {
		opts = append(opts, grpc.WithTransportCredentials(insecure.NewCredentials()))
	}

	token, ok, err := cfg.token(taskruntime.FileToken)
	if err != nil {
		return nil, nil, err
	}
	if ok {
		if !cfg.TLS {
			return nil, nil, errors.New("a bearer token needs TLS, but TLS is off")
		}
		opts = append(opts, grpc.WithPerRPCCredentials(bearer{token: token}))
	}

	var prom PromQuerier
	if cfg.PrometheusURL != "" {
		p, err := promClient(cfg)
		if err != nil {
			return nil, nil, err
		}
		prom = p
	}

	conn, err := grpc.NewClient(cfg.HostPort, opts...)
	if err != nil {
		return nil, nil, fmt.Errorf("connecting to %s: %w", cfg.HostPort, err)
	}

	return &Collector{
		Frontend:   workflowservice.NewWorkflowServiceClient(conn),
		Operator:   operatorservice.NewOperatorServiceClient(conn),
		Admin:      NewNodeCounter(conn),
		Prometheus: prom,
		Selector:   cfg.PrometheusSelector,
		Window:     cfg.Window,
		Now:        time.Now,
		Log:        slog.Default(),
	}, conn, nil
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

func frontendTLS(cfg Config) (*tls.Config, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: cfg.ServerName}
	if tc.ServerName == "" {
		host, _, err := net.SplitHostPort(cfg.HostPort)
		if err != nil {
			return nil, fmt.Errorf("parsing host port %q: %w", cfg.HostPort, err)
		}
		tc.ServerName = host
	}

	if err := rootCAs(cfg, taskruntime.FileCA, tc); err != nil {
		return nil, err
	}

	cert, haveCert, err := cfg.read(taskruntime.FileTLSCert)
	if err != nil {
		return nil, err
	}
	key, haveKey, err := cfg.read(taskruntime.FileTLSKey)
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

// rootCAs sets tc.RootCAs from file when present, else leaves the system
// pool in effect.
func rootCAs(cfg Config, file string, tc *tls.Config) error {
	pem, ok, err := cfg.read(file)
	if err != nil || !ok {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return fmt.Errorf("%s holds no PEM certificates", file)
	}
	tc.RootCAs = pool
	return nil
}

func promClient(cfg Config) (promv1.API, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if err := rootCAs(cfg, taskruntime.FilePromCA, tc); err != nil {
		return nil, err
	}

	var rt http.RoundTripper = &http.Transport{
		Proxy:               nil,
		TLSClientConfig:     tc,
		TLSHandshakeTimeout: 10 * time.Second,
	}

	token, ok, err := cfg.token(taskruntime.FilePromToken)
	if err != nil {
		return nil, err
	}
	if ok {
		u, err := url.Parse(cfg.PrometheusURL)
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
	c, err := promapi.NewClient(promapi.Config{Address: cfg.PrometheusURL, Client: hc})
	if err != nil {
		return nil, fmt.Errorf("creating the Prometheus client: %w", err)
	}
	return promv1.NewAPI(c), nil
}
