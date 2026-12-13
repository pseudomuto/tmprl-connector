package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/caller/v1"
	identityv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/identityadmin/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/siteadmin/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/taskadmin/v1"
	tasksv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/tasks/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/tasks"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/server"
)

// startupCheckTimeout bounds NewServer's whole startup check sequence: the
// schema check, bootstrap, building the Dex platform client, and the first
// load of the registrations.
const startupCheckTimeout = 10 * time.Second

// policy is who may call what, once authenticated. AccountsService,
// IdentityAdminService, SiteAdminService, and TaskAdminService act on the
// account ID in the request (SiteAdminService.ListSiteHealth on every
// account), so only global admins may call them. SitesService mints
// identities and IdentityService decides who can sign in to the caller's
// account, so each of their RPCs needs an account admin. TasksService only
// reads the caller's own account's tasks, so any of its users may call it.
var policy = server.Policy{
	GlobalAdminOnly: []string{
		accounts.AccountsService_ServiceDesc.ServiceName,
		identityadmin.IdentityAdminService_ServiceDesc.ServiceName,
		siteadmin.SiteAdminService_ServiceDesc.ServiceName,
		taskadmin.TaskAdminService_ServiceDesc.ServiceName,
	},
	Tenant: identity.RequireAccount,
	MethodRules: map[string]map[string]func(context.Context) error{
		identityv1.IdentityService_ServiceDesc.ServiceName: {
			identityv1.IdentityService_CreateProvider_FullMethodName: identity.RequireAccountAdmin,
			identityv1.IdentityService_GetProvider_FullMethodName:    identity.RequireAccountAdmin,
			identityv1.IdentityService_ListProviders_FullMethodName:  identity.RequireAccountAdmin,
			identityv1.IdentityService_UpdateProvider_FullMethodName: identity.RequireAccountAdmin,
			identityv1.IdentityService_DeleteProvider_FullMethodName: identity.RequireAccountAdmin,
		},
		sites.SitesService_ServiceDesc.ServiceName: {
			sites.SitesService_CreateSite_FullMethodName:           identity.RequireAccountAdmin,
			sites.SitesService_GetSite_FullMethodName:              identity.RequireAccountAdmin,
			sites.SitesService_ListSites_FullMethodName:            identity.RequireAccountAdmin,
			sites.SitesService_ListSiteHealthEvents_FullMethodName: identity.RequireAccountAdmin,
			sites.SitesService_UpdateSite_FullMethodName:           identity.RequireAccountAdmin,
			sites.SitesService_DeleteSite_FullMethodName:           identity.RequireAccountAdmin,
			sites.SitesService_IssueCertificate_FullMethodName:     identity.RequireAccountAdmin,
		},
	},
}

// Config configures the control plane server.
type Config struct {
	// Store is the control plane's database. Required. The caller opens and
	// closes it: close it only after the server has stopped, so RPCs draining
	// during a graceful shutdown can still reach the database.
	Store *store.Store

	// Dex manages the accounts' identity providers, which live in the Dex
	// broker. Required. Like Store, the caller dials and closes it, after
	// the server has stopped.
	Dex *dex.Client

	// SiteWorkflows ends a site's workflow when the site is deleted.
	// Required. In production it's a *sitewf.Client.
	SiteWorkflows siteWorkflows

	// Tasks is the registry of task kinds global admins can create, and
	// the image each runs in. Required, though it may have no available
	// kinds, in which case creating a task fails.
	Tasks *tasks.Registry

	// TaskWorkflows starts a new task's workflow and nudges a task's
	// workflow when the task is cancelled or its site deleted. Required. In
	// production it's a *taskwf.Client.
	TaskWorkflows taskWorkflows

	// CertFile and KeyFile are the server's TLS certificate and private key
	// (PEM). They're reloaded when the files change, so rotated certificates
	// are picked up without a restart.
	CertFile string
	KeyFile  string

	// BrokerIssuer is the Dex broker's issuer URL. Required: users are the
	// only callers, and only tokens Dex issued are accepted.
	BrokerIssuer string

	// Broker supplies the registrations users are verified against: each
	// account's Dex client and connectors. It's reloaded every
	// TrustReloadInterval and after every identity provider write. When
	// nil, it's dex.NewSource over Dex and Store's active accounts, so a
	// deleted account's users are rejected once it reloads. Admins of
	// identity.PlatformAccountID are global admins.
	Broker identity.BrokerSource

	// OIDCCAFile is an optional PEM bundle of root CAs to trust, on top of
	// the system roots, when fetching the broker's discovery document and
	// keys.
	OIDCCAFile string

	// OIDCAllowedPrivateHosts are the hosts the broker's document and keys
	// may be fetched from even though they resolve to internal addresses
	// (see identity.NewOIDCHTTPClient, which refuses every other internal
	// destination). BrokerKeysURL's host needn't be listed: it's allowed
	// implicitly, for this client only.
	OIDCAllowedPrivateHosts []string

	// BrokerKeysURL, when set, is where the broker's signing keys are
	// fetched from (https only), instead of the discovery document at
	// BrokerIssuer. Use it when the issuer is a public URL this server may
	// not reach: point it at Dex's in-cluster web endpoint. Its host is
	// allowed to resolve to internal addresses for the key fetch alone, on
	// top of OIDCAllowedPrivateHosts; it isn't added to the hosts
	// connector issuers may name. Tokens must still carry BrokerIssuer as
	// their iss.
	BrokerKeysURL string

	// OIDCHTTPClient replaces the client built from OIDCCAFile and
	// OIDCAllowedPrivateHosts. It's for tests: it bypasses the destination
	// checks unless it comes from identity.NewOIDCHTTPClient.
	OIDCHTTPClient *http.Client

	// DenylistFile optionally lists identities issuance must refuse, one per
	// line: "account <account-id>" or "site <account-id>/<id>"
	// (fingerprint entries are accepted but only matter to the data plane).
	// Reloaded every TrustReloadInterval.
	DenylistFile string

	// SiteCACertFile and SiteCAKeyFile are the issuing CA (PEM) that signs
	// site certificates. Set both to serve sites.v1.SitesService; with
	// neither, it isn't served and the key needn't be online. Rotated files
	// are picked up without a restart.
	SiteCACertFile string
	SiteCAKeyFile  string

	// SiteCertLifetime is how long issued certificates are valid,
	// capped at the issuing CA's expiry. Defaults to
	// server.DefaultSiteCertLifetime when zero.
	SiteCertLifetime time.Duration

	// DexCallTimeout bounds each identity provider RPC's work in Dex,
	// including the account row lock held around it, so a Dex that stops
	// answering can't keep a transaction open and a pool connection pinned.
	// Defaults to 10 seconds when zero.
	DexCallTimeout time.Duration

	// TrustReloadInterval is how often Broker and DenylistFile are
	// reloaded. Defaults to identity.DefaultTrustReloadInterval when zero.
	TrustReloadInterval time.Duration

	// Logger receives RPC logs, failed handshakes, and recovered panics.
	Logger logr.Logger

	// ShutdownTimeout bounds graceful shutdown. Defaults to
	// server.DefaultShutdownTimeout when zero.
	ShutdownTimeout time.Duration
}

// NewServer builds the control plane server from cfg. It fails if the TLS or
// denylist files are missing or invalid, if the database hasn't had every
// migration applied (store.ErrSchemaOutdated), if it hasn't been
// bootstrapped (store.ErrNotBootstrapped), if Dex has no client for the
// platform account (so nobody could become a global admin), or if the
// broker's registrations can't be loaded.
//
// The server never asks for client certificates (tls.NoClientCert) and its
// authenticator rejects them anyway, so it works behind any TLS-terminating
// proxy and only ever identifies users.
func NewServer(cfg Config) (*server.Server, error) {
	if cfg.Store == nil {
		return nil, errors.New("a store is required: the control plane keeps its records in Postgres")
	}

	ctx, cancel := context.WithTimeout(context.Background(), startupCheckTimeout)
	defer cancel()
	if err := cfg.Store.CheckSchema(ctx); err != nil {
		return nil, fmt.Errorf("checking database schema: %w", err)
	}

	if cfg.BrokerIssuer == "" {
		return nil, errors.New("a broker issuer is required: the control plane only serves users with Dex's tokens")
	}

	if cfg.Dex == nil {
		return nil, errors.New("a Dex client is required: identity providers live in the Dex broker")
	}

	if cfg.SiteWorkflows == nil {
		return nil, errors.New("site workflows are required: deleting a site ends its workflow")
	}

	if cfg.Tasks == nil {
		return nil, errors.New("a task registry is required: it decides which tasks can be created")
	}

	if cfg.TaskWorkflows == nil {
		return nil, errors.New("task workflows are required: every task runs in a workflow")
	}

	if err := cfg.Store.CheckBootstrapped(ctx); err != nil {
		return nil, fmt.Errorf("checking the platform account is bootstrapped: %w", err)
	}
	if err := checkPlatformClient(ctx, cfg.Dex); err != nil {
		return nil, err
	}

	oidcClient := cfg.OIDCHTTPClient
	if oidcClient == nil {
		allowed, err := verifierPrivateHosts(cfg.OIDCAllowedPrivateHosts, cfg.BrokerKeysURL)
		if err != nil {
			return nil, err
		}
		if oidcClient, err = newOIDCHTTPClient(cfg.OIDCCAFile, allowed); err != nil {
			return nil, err
		}
	}

	source := cfg.Broker
	if source == nil {
		source = dex.NewSource(cfg.Dex, cfg.Store.ListActiveAccountIDs)
	}
	var brokerOpts []identity.BrokerVerifierOption
	if cfg.BrokerKeysURL != "" {
		brokerOpts = append(brokerOpts, identity.WithBrokerKeysURL(cfg.BrokerKeysURL))
	}
	verifier, err := identity.NewBrokerVerifier(
		ctx, cfg.BrokerIssuer, source, oidcClient, cfg.Logger.WithName("broker"), brokerOpts...,
	)
	if err != nil {
		return nil, fmt.Errorf("loading broker registrations: %w", err)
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
			verifier.Run(ctx, reload)
			return nil
		},
		func(ctx context.Context) error {
			denylist.Run(ctx, reload)
			return nil
		},
	}

	issuer, err := server.NewCertificateIssuer(
		cfg.SiteCACertFile, cfg.SiteCAKeyFile, cfg.SiteCertLifetime)
	if err != nil {
		return nil, err
	}
	if issuer != nil {
		background = append(background, func(ctx context.Context) error {
			if err := issuer.Start(ctx); err != nil {
				return fmt.Errorf("watching site issuing CA: %w", err)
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
			Authenticator: identity.NewUserAuthenticator(verifier, cfg.Logger.WithName("auth")),
			Policy:        policy,
			Register: func(srv grpc.ServiceRegistrar) {
				accounts.RegisterAccountsServiceServer(srv, &AccountsService{
					store:  cfg.Store,
					logger: cfg.Logger.WithName("accounts"),
				})
				providers := providers{
					dex:     cfg.Dex,
					store:   cfg.Store,
					timeout: cfg.DexCallTimeout,
					reload:  verifier.Reload,
					logger:  cfg.Logger.WithName("identity"),
				}
				caller.RegisterCallerServiceServer(srv, &CallerService{})
				identityv1.RegisterIdentityServiceServer(srv, &IdentityService{providers: providers})
				identityadmin.RegisterIdentityAdminServiceServer(srv, &IdentityAdminService{providers: providers})
				taskService := taskService{
					store:     cfg.Store,
					registry:  cfg.Tasks,
					workflows: cfg.TaskWorkflows,
					logger:    cfg.Logger.WithName("tasks"),
				}
				tasksv1.RegisterTasksServiceServer(srv, &TasksService{taskService: taskService})
				taskadmin.RegisterTaskAdminServiceServer(srv, &TaskAdminService{taskService: taskService})
				siteService := siteService{store: cfg.Store, logger: cfg.Logger.WithName("sites")}
				// SiteAdminService only reads, so unlike SitesService it doesn't
				// need the issuing CA.
				siteadmin.RegisterSiteAdminServiceServer(srv, &SiteAdminService{siteService: siteService})
				if issuer != nil {
					sites.RegisterSitesServiceServer(srv, &SitesService{
						siteService: siteService,
						workflows:   cfg.SiteWorkflows,
						tasks:       cfg.TaskWorkflows,
						signer:      server.NewCertificateSigner(issuer, denylist, cfg.Logger.WithName("sites")),
					})
				}
			},
			Background: background,
		},
	)
}

// checkPlatformClient makes sure Dex has the platform account's client with
// at least one connector. Without one nobody can sign in as a global admin,
// so the server refuses to start rather than serve an API nobody can
// administer.
func checkPlatformClient(ctx context.Context, d *dex.Client) error {
	allowed, ok, err := d.AllowedConnectors(ctx, identity.PlatformAccountID)
	if err != nil {
		return fmt.Errorf("checking the platform account's identity providers in Dex: %w", err)
	}
	if !ok || len(allowed) == 0 {
		return errors.New("the platform account has no identity provider in Dex; run controlplane bootstrap")
	}

	return nil
}

// newOIDCHTTPClient returns the client for OIDC discovery and key fetches:
// identity.NewOIDCHTTPClient trusting the system roots plus the CAs in
// caFile, when it's set, and allowing allowedPrivateHosts.
func newOIDCHTTPClient(caFile string, allowedPrivateHosts []string) (*http.Client, error) {
	pool, err := rootPool(caFile)
	if err != nil {
		return nil, err
	}

	return identity.NewOIDCHTTPClient(identity.OIDCClientConfig{
		RootCAs:             pool,
		AllowedPrivateHosts: allowedPrivateHosts,
	}), nil
}

// verifierPrivateHosts returns the private hosts the broker verifier's
// client may reach: allowed plus, when keysURL is set, its host, since the
// operator chose that URL for the broker's keys. The addition is the
// verifier's alone; connector issuers are checked against allowed only, so
// the broker's in-cluster host never becomes an issuer accounts can name.
func verifierPrivateHosts(allowed []string, keysURL string) ([]string, error) {
	if keysURL == "" {
		return allowed, nil
	}

	u, err := url.Parse(keysURL)
	if err != nil {
		return nil, fmt.Errorf("parsing the broker keys URL: %w", err)
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("broker keys URL %q has no host", u.Redacted())
	}

	return append(slices.Clone(allowed), u.Hostname()), nil
}

// rootPool returns the system roots plus the CAs in caFile, or nil (meaning
// the system roots alone) when caFile is empty.
func rootPool(caFile string) (*x509.CertPool, error) {
	if caFile == "" {
		return nil, nil
	}

	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("reading OIDC CA file: %w", err)
	}

	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("loading system root CAs: %w", err)
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("no PEM certificates found in OIDC CA file %s", caFile)
	}

	return pool, nil
}
