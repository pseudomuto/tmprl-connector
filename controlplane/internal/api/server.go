package api

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/serviceaccounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/server"
)

// schemaCheckTimeout bounds NewServer's check that the database is migrated.
const schemaCheckTimeout = 10 * time.Second

// policy is who may call what, once authenticated. AccountsService acts on
// the account ID in the request, so only global admins may call it.
// ServiceAccountsService mints identities, so each of its RPCs has its own
// rule.
var policy = server.Policy{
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
	// Store is the control plane's database. Required. The caller opens and
	// closes it: close it only after the server has stopped, so RPCs draining
	// during a graceful shutdown can still reach the database.
	Store *store.Store

	// CertFile and KeyFile are the server's TLS certificate and private key
	// (PEM). They're reloaded when the files change, so rotated certificates
	// are picked up without a restart.
	CertFile string
	KeyFile  string

	// Issuers supplies the OpenID Connect providers whose tokens are
	// accepted. Required: users are the only callers. It's reloaded every
	// TrustReloadInterval; in production it's Store, so providers live in the
	// database. Admins of identity.PlatformAccountID are global admins.
	Issuers identity.IssuerSource

	// OIDCHTTPClient fetches providers' discovery documents and keys, e.g. to go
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
	// server.DefaultServiceAccountCertLifetime when zero.
	ServiceAccountCertLifetime time.Duration

	// TrustReloadInterval is how often the OIDC providers and DenylistFile
	// are reloaded. Defaults to identity.DefaultTrustReloadInterval when zero.
	TrustReloadInterval time.Duration

	// Logger receives RPC logs, failed handshakes, and recovered panics.
	Logger logr.Logger

	// ShutdownTimeout bounds graceful shutdown. Defaults to
	// server.DefaultShutdownTimeout when zero.
	ShutdownTimeout time.Duration
}

// NewServer builds the control plane server from cfg. It fails if the TLS or
// denylist files are missing or invalid, if the database hasn't had every
// migration applied (store.ErrSchemaOutdated), or if it hasn't been
// bootstrapped with a platform provider (store.ErrNotBootstrapped).
//
// The server never asks for client certificates (tls.NoClientCert) and its
// authenticator rejects them anyway, so it works behind any TLS-terminating
// proxy and only ever identifies users.
func NewServer(cfg Config) (*server.Server, error) {
	if cfg.Store == nil {
		return nil, errors.New("a store is required: the control plane keeps its records in Postgres")
	}

	ctx, cancel := context.WithTimeout(context.Background(), schemaCheckTimeout)
	defer cancel()
	if err := cfg.Store.CheckSchema(ctx); err != nil {
		return nil, fmt.Errorf("checking database schema: %w", err)
	}

	if cfg.Issuers == nil {
		return nil, errors.New("an issuer source is required: the control plane only serves users with OIDC tokens")
	}

	if err := cfg.Store.CheckBootstrapped(ctx); err != nil {
		return nil, fmt.Errorf("checking the platform account is bootstrapped (run `controlplane bootstrap`): %w", err)
	}

	issuers, err := identity.NewIssuerStore(ctx, cfg.Issuers, cfg.OIDCHTTPClient, cfg.Logger.WithName("oidc"))
	if err != nil {
		return nil, fmt.Errorf("loading OIDC providers: %w", err)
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
			ClientAuth:    tls.NoClientCert,
			Authenticator: identity.NewUserAuthenticator(issuers),
			Policy:        policy,
			Register: func(srv grpc.ServiceRegistrar) {
				accounts.RegisterAccountsServiceServer(srv, &AccountsService{
					store:  cfg.Store,
					logger: cfg.Logger.WithName("accounts"),
				})
				if issuer != nil {
					serviceaccounts.RegisterServiceAccountsServiceServer(srv, &ServiceAccountsService{
						signer: server.NewCertificateSigner(issuer, denylist, cfg.Logger.WithName("serviceaccounts")),
					})
				}
			},
			Background: background,
		},
	)
}
