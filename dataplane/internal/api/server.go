package api

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"

	"github.com/pseudomuto/tmprl-connector/dataplane/api/certificates/v1"
	"github.com/pseudomuto/tmprl-connector/dataplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/server"
)

// policy is who may call what, once authenticated. Only service accounts can
// authenticate to the data plane at all; requiring one again here keeps that
// true even if the authenticator changes. CertificatesService mints
// identities, so each of its RPCs has its own rule.
var policy = server.Policy{
	Tenant: identity.RequireServiceAccount,
	MethodRules: map[string]map[string]func(context.Context) error{
		certificates.CertificatesService_ServiceDesc.ServiceName: {
			certificates.CertificatesService_Renew_FullMethodName: identity.RequireServiceAccount,
		},
	},
}

// Config configures the data plane server.
type Config struct {
	// CertFile and KeyFile are the server's TLS certificate and private key
	// (PEM). They're reloaded when the files change, so rotated certificates
	// are picked up without a restart.
	CertFile string
	KeyFile  string

	// ClientCAFile is the PEM bundle of root CAs for client certificates.
	// Clients must present a chain of exactly leaf -> issuing CA -> root,
	// where the leaf carries its identity as tmprl://accounts/<account-id>
	// and tmprl://service-accounts/<name> URI SANs. Several roots can be
	// listed side by side (e.g. during root rotation). Reloaded every
	// TrustReloadInterval. Required.
	ClientCAFile string

	// DenylistFile optionally lists client certificates and identities to
	// reject, one per line: SHA-256 fingerprints (a leaf or an issuing CA),
	// "account <account-id>", or "service-account <account-id>/<name>".
	// Reloaded every TrustReloadInterval.
	DenylistFile string

	// ServiceAccountAssertionAudience optionally lets service accounts
	// authenticate with a bearer token instead of mTLS, e.g. behind a
	// TLS-terminating proxy: a JWT they sign with their certificate's key
	// (see identity.AssertionVerifier). It's the aud the assertions must
	// carry, so use a value unique to this server, such as its public URL.
	// When it's set, client certificates become optional at the TLS handshake
	// and every RPC needs a certificate or an assertion.
	ServiceAccountAssertionAudience string

	// ServiceAccountCACertFile and ServiceAccountCAKeyFile are the issuing CA
	// (PEM) that signs renewed service account certificates. Set both to
	// serve certificates.v1.CertificatesService; with neither, it isn't
	// served and the key needn't be online. The CA should chain to a root in
	// ClientCAFile. Rotated files are picked up without a restart.
	ServiceAccountCACertFile string
	ServiceAccountCAKeyFile  string

	// ServiceAccountCertLifetime is how long renewed certificates are valid,
	// capped at the issuing CA's expiry. Defaults to
	// server.DefaultServiceAccountCertLifetime when zero.
	ServiceAccountCertLifetime time.Duration

	// TrustReloadInterval is how often ClientCAFile and DenylistFile are
	// re-read. Defaults to identity.DefaultTrustReloadInterval when zero.
	TrustReloadInterval time.Duration

	// Logger receives RPC logs, failed handshakes, and recovered panics.
	Logger logr.Logger

	// ShutdownTimeout bounds graceful shutdown. Defaults to
	// server.DefaultShutdownTimeout when zero.
	ShutdownTimeout time.Duration
}

// NewServer builds the data plane server from cfg. It fails if the TLS or
// trust files are missing or invalid.
func NewServer(cfg Config) (*server.Server, error) {
	if cfg.ClientCAFile == "" {
		return nil, errors.New("ClientCAFile is required: the data plane authenticates service accounts by certificate")
	}

	trust, err := identity.NewTrustStore(cfg.ClientCAFile, cfg.DenylistFile, cfg.Logger.WithName("trust"))
	if err != nil {
		return nil, fmt.Errorf("loading client trust configuration: %w", err)
	}

	reload := cfg.TrustReloadInterval
	if reload == 0 {
		reload = identity.DefaultTrustReloadInterval
	}
	background := []func(context.Context) error{
		func(ctx context.Context) error {
			trust.Run(ctx, reload)
			return nil
		},
	}

	// With only mTLS, the handshake can insist on a client certificate. With
	// assertions, a caller may instead send a bearer token, so a certificate
	// is optional at the handshake and the auth interceptor requires one or
	// the other per RPC.
	clientAuth := tls.RequireAndVerifyClientCert
	var assertions *identity.AssertionVerifier
	if cfg.ServiceAccountAssertionAudience != "" {
		assertions, err = identity.NewAssertionVerifier(trust, cfg.ServiceAccountAssertionAudience)
		if err != nil {
			return nil, fmt.Errorf("configuring service account assertions: %w", err)
		}
		clientAuth = tls.VerifyClientCertIfGiven
	}

	issuer, err := server.NewCertificateIssuer(
		cfg.ServiceAccountCACertFile, cfg.ServiceAccountCAKeyFile, cfg.ServiceAccountCertLifetime)
	if err != nil {
		return nil, err
	}
	if issuer != nil {
		background = append(background, func(ctx context.Context) error {
			if err := issuer.Start(ctx); err != nil {
				return fmt.Errorf("watching service account issuing CA: %w", err)
			}
			return nil
		})
	}

	return server.New(
		server.Config{
			CertFile:        cfg.CertFile,
			KeyFile:         cfg.KeyFile,
			Logger:          cfg.Logger,
			ShutdownTimeout: cfg.ShutdownTimeout,
		},
		server.Plane{
			ClientAuth:    clientAuth,
			Trust:         trust,
			Authenticator: identity.NewServiceAccountAuthenticator(assertions, cfg.Logger.WithName("auth")),
			Policy:        policy,
			Register: func(srv grpc.ServiceRegistrar) {
				sites.RegisterSitesServiceServer(srv, &SitesService{})
				if issuer != nil {
					certificates.RegisterCertificatesServiceServer(srv, &CertificatesService{
						signer: server.NewCertificateSigner(issuer, trust, cfg.Logger.WithName("certificates")),
					})
				}
			},
			Background: background,
		},
	)
}
