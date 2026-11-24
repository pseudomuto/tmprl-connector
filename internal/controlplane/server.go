package controlplane

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"

	"github.com/pseudomuto/tmprl-connector/controlplane/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/serviceaccounts/v1"
	"github.com/pseudomuto/tmprl-connector/dataplane/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/apiserver"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// policy is who may call what, once authenticated. AccountsService acts on
// the account ID in the request, so only global admins may call it.
// ServiceAccountsService mints identities, so each of its RPCs has its own
// rule.
var policy = apiserver.Policy{
	GlobalAdminOnly: []string{accounts.AccountsService_ServiceDesc.ServiceName},
	Tenant:          identity.RequireAccount,
	MethodRules: map[string]map[string]func(context.Context) error{
		serviceaccounts.ServiceAccountsService_ServiceDesc.ServiceName: {
			serviceaccounts.ServiceAccountsService_IssueCertificate_FullMethodName: identity.RequireAccountAdmin,
			serviceaccounts.ServiceAccountsService_RenewCertificate_FullMethodName: identity.RequireServiceAccount,
		},
	},
}

// Config configures the server.
type Config struct {
	// CertFile and KeyFile are the server's TLS certificate and private key
	// (PEM). They're reloaded when the files change, so rotated
	// certificates are picked up without a restart.
	CertFile string
	KeyFile  string

	// ClientCAFile is the PEM bundle of root CAs for client certificates.
	// Clients must present a chain of exactly leaf -> issuing CA -> root,
	// where the leaf carries its identity as tmprl://accounts/<account-id>
	// and tmprl://service-accounts/<name> URI SANs. Several roots can be
	// listed side by side (e.g. during root rotation). Reloaded every
	// TrustReloadInterval.
	ClientCAFile string

	// OIDCIssuersFile optionally enables bearer tokens alongside client
	// certificates. It registers the OpenID Connect issuers whose tokens
	// are accepted: an optional platform issuer for global admins, and one
	// issuer per account (see identity.IssuerStore for the format). When
	// it's set, client certificates become optional at the TLS handshake
	// and every RPC needs one or the other. Reloaded every
	// TrustReloadInterval.
	OIDCIssuersFile string

	// OIDCHTTPClient fetches issuers' discovery documents and keys, e.g.
	// to go through a proxy or trust a private CA. Defaults to a client
	// with a 10 second timeout when nil.
	OIDCHTTPClient *http.Client

	// ServiceAccountAssertionAudience optionally lets service accounts
	// authenticate with a bearer token instead of mTLS, e.g. behind a
	// TLS-terminating proxy: a JWT they sign with their certificate's key
	// (see identity.AssertionVerifier). It's the aud the assertions must
	// carry, so use a value unique to this control plane, such as its
	// public URL. When it's set, client certificates become optional at
	// the TLS handshake and every RPC needs a certificate or a token.
	ServiceAccountAssertionAudience string

	// ServiceAccountCACertFile and ServiceAccountCAKeyFile are the issuing
	// CA (PEM) that signs service account certificates. Set both to serve
	// serviceaccounts.v1.ServiceAccountsService; with neither, it isn't
	// served and the key needn't be online. The CA should chain to a root
	// in ClientCAFile. Rotated files are picked up without a restart.
	ServiceAccountCACertFile string
	ServiceAccountCAKeyFile  string

	// ServiceAccountCertLifetime is how long issued certificates are
	// valid, capped at the issuing CA's expiry. Defaults to
	// apiserver.DefaultServiceAccountCertLifetime when zero.
	ServiceAccountCertLifetime time.Duration

	// DenylistFile optionally lists client certificates and identities to
	// reject, one per line: SHA-256 fingerprints (a leaf or an issuing
	// CA), "account <account-id>", or
	// "service-account <account-id>/<name>". Reloaded every
	// TrustReloadInterval.
	DenylistFile string

	// TrustReloadInterval is how often ClientCAFile,
	// DenylistFile, and OIDCIssuersFile are re-read. Defaults to
	// identity.DefaultTrustReloadInterval when zero.
	TrustReloadInterval time.Duration

	// Logger receives RPC logs and recovered panics.
	Logger logr.Logger

	// ShutdownTimeout bounds graceful shutdown. Defaults to
	// apiserver.DefaultShutdownTimeout when zero.
	ShutdownTimeout time.Duration
}

// NewServer builds the server from cfg. It fails if the TLS or trust files
// are missing or invalid.
func NewServer(cfg Config) (*apiserver.Server, error) {
	if cfg.ClientCAFile == "" {
		return nil, errors.New("ClientCAFile is required")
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

	// Without issuers or assertions, only client certificates over mTLS are
	// accepted, so the handshake can insist on one. With either, a caller may
	// instead send a bearer token, so a certificate is optional at the
	// handshake and the auth interceptor requires one or the other per RPC.
	clientAuth := tls.RequireAndVerifyClientCert
	var issuers *identity.IssuerStore
	if cfg.OIDCIssuersFile != "" {
		issuers, err = identity.NewIssuerStore(cfg.OIDCIssuersFile, cfg.OIDCHTTPClient, cfg.Logger.WithName("oidc"))
		if err != nil {
			return nil, fmt.Errorf("loading OIDC issuers: %w", err)
		}
		clientAuth = tls.VerifyClientCertIfGiven
		background = append(background, func(ctx context.Context) error {
			issuers.Run(ctx, reload)
			return nil
		})
	}
	var assertions *identity.AssertionVerifier
	if cfg.ServiceAccountAssertionAudience != "" {
		assertions, err = identity.NewAssertionVerifier(trust, cfg.ServiceAccountAssertionAudience)
		if err != nil {
			return nil, fmt.Errorf("configuring service account assertions: %w", err)
		}
		clientAuth = tls.VerifyClientCertIfGiven
	}

	issuer, err := apiserver.NewCertificateIssuer(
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

	return apiserver.New(
		apiserver.Config{
			CertFile:        cfg.CertFile,
			KeyFile:         cfg.KeyFile,
			Logger:          cfg.Logger,
			ShutdownTimeout: cfg.ShutdownTimeout,
		},
		apiserver.Plane{
			ClientAuth:    clientAuth,
			Trust:         trust,
			Authenticator: identity.NewAuthenticator(issuers, assertions),
			Policy:        policy,
			Register: func(srv grpc.ServiceRegistrar) {
				sites.RegisterSitesServiceServer(srv, &SitesService{})
				accounts.RegisterAccountsServiceServer(srv, &AccountsService{})
				if issuer != nil {
					serviceaccounts.RegisterServiceAccountsServiceServer(srv, &ServiceAccountsService{
						signer: apiserver.NewCertificateSigner(issuer, trust, cfg.Logger.WithName("serviceaccounts")),
					})
				}
			},
			Background: background,
		},
	)
}
