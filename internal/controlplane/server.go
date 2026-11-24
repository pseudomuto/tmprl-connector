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
		},
	},
}

// Config configures the control plane server.
type Config struct {
	// CertFile and KeyFile are the server's TLS certificate and private key
	// (PEM). They're reloaded when the files change, so rotated certificates
	// are picked up without a restart.
	CertFile string
	KeyFile  string

	// OIDCIssuersFile registers the OpenID Connect issuers whose tokens are
	// accepted: an optional platform issuer for global admins, and one issuer
	// per account (see identity.IssuerStore for the format). Reloaded every
	// TrustReloadInterval. Required: users are the only callers.
	OIDCIssuersFile string

	// OIDCHTTPClient fetches issuers' discovery documents and keys, e.g. to go
	// through a proxy or trust a private CA. Defaults to a client with a 10
	// second timeout when nil.
	OIDCHTTPClient *http.Client

	// DenylistFile optionally lists identities issuance must refuse, one per
	// line: "account <account-id>" or "service-account <account-id>/<name>"
	// (fingerprint entries are accepted but only matter to the data plane).
	// Reloaded every TrustReloadInterval.
	DenylistFile string

	// ServiceAccountCACertFile and ServiceAccountCAKeyFile are the issuing CA
	// (PEM) that signs service account certificates. Set both to serve
	// serviceaccounts.v1.ServiceAccountsService; with neither, it isn't
	// served and the key needn't be online. Rotated files are picked up
	// without a restart.
	ServiceAccountCACertFile string
	ServiceAccountCAKeyFile  string

	// ServiceAccountCertLifetime is how long issued certificates are valid,
	// capped at the issuing CA's expiry. Defaults to
	// apiserver.DefaultServiceAccountCertLifetime when zero.
	ServiceAccountCertLifetime time.Duration

	// TrustReloadInterval is how often OIDCIssuersFile and DenylistFile are
	// re-read. Defaults to identity.DefaultTrustReloadInterval when zero.
	TrustReloadInterval time.Duration

	// Logger receives RPC logs, failed handshakes, and recovered panics.
	Logger logr.Logger

	// ShutdownTimeout bounds graceful shutdown. Defaults to
	// apiserver.DefaultShutdownTimeout when zero.
	ShutdownTimeout time.Duration
}

// NewServer builds the control plane server from cfg. It fails if the TLS,
// OIDC, or denylist files are missing or invalid.
//
// The server never asks for client certificates (tls.NoClientCert) and its
// authenticator rejects them anyway, so it works behind any TLS-terminating
// proxy and only ever identifies users.
func NewServer(cfg Config) (*apiserver.Server, error) {
	if cfg.OIDCIssuersFile == "" {
		return nil, errors.New("OIDCIssuersFile is required: the control plane only serves users with OIDC tokens")
	}

	issuers, err := identity.NewIssuerStore(cfg.OIDCIssuersFile, cfg.OIDCHTTPClient, cfg.Logger.WithName("oidc"))
	if err != nil {
		return nil, fmt.Errorf("loading OIDC issuers: %w", err)
	}

	denylist, err := identity.NewDenylist(cfg.DenylistFile, cfg.Logger.WithName("denylist"))
	if err != nil {
		return nil, fmt.Errorf("loading denylist: %w", err)
	}

	reload := cfg.TrustReloadInterval
	if reload == 0 {
		reload = identity.DefaultTrustReloadInterval
	}
	background := []func(context.Context) error{
		func(ctx context.Context) error {
			issuers.Run(ctx, reload)
			return nil
		},
		func(ctx context.Context) error {
			denylist.Run(ctx, reload)
			return nil
		},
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
			ClientAuth:    tls.NoClientCert,
			Authenticator: identity.NewUserAuthenticator(issuers),
			Policy:        policy,
			Register: func(srv grpc.ServiceRegistrar) {
				accounts.RegisterAccountsServiceServer(srv, &AccountsService{})
				if issuer != nil {
					serviceaccounts.RegisterServiceAccountsServiceServer(srv, &ServiceAccountsService{
						signer: apiserver.NewCertificateSigner(issuer, denylist, cfg.Logger.WithName("serviceaccounts")),
					})
				}
			},
			Background: background,
		},
	)
}
