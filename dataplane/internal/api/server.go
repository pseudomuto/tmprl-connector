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
	"github.com/pseudomuto/tmprl-connector/dataplane/api/status/v1"
	"github.com/pseudomuto/tmprl-connector/dataplane/api/taskreports/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/server"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/taskwf"
)

const (
	// temporalTimeout bounds how long an RPC waits on Temporal, so a down or
	// slow cluster fails the RPC rather than hanging the operator. It is the
	// bound for callers that send no deadline; a caller's own deadline
	// shortens it (see deadlineMargin).
	temporalTimeout = 5 * time.Second

	// deadlineMargin is how much of a caller's remaining deadline the
	// Temporal call leaves unused. gRPC propagates the client's deadline, so
	// without it the client's own deadline fires first and it sees
	// DeadlineExceeded instead of the Unavailable error the services return.
	deadlineMargin = 2 * time.Second
)

type (
	// heartbeater delivers a site's heartbeat to its workflow and returns
	// the site's deliveries. *sitewf.Client implements it.
	heartbeater interface {
		Heartbeat(ctx context.Context, accountID, siteID string, hb sitewf.Heartbeat) (*sitewf.HeartbeatResult, error)
	}

	// reporter delivers a site's report on one of its tasks to the task's
	// workflow. *taskwf.Client implements it.
	reporter interface {
		Report(ctx context.Context, accountID, taskID string, r taskwf.Report) error
	}
)

// policy is who may call what, once authenticated. Only sites can
// authenticate to the data plane at all; requiring one again here keeps that
// true even if the authenticator changes. CertificatesService mints
// identities, so each of its RPCs has its own rule.
var policy = server.Policy{
	Tenant: identity.RequireSite,
	MethodRules: map[string]map[string]func(context.Context) error{
		certificates.CertificatesService_ServiceDesc.ServiceName: {
			certificates.CertificatesService_Renew_FullMethodName: identity.RequireSite,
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
	// and tmprl://sites/<id> URI SANs. Several roots can be
	// listed side by side (e.g. during root rotation). Reloaded every
	// TrustReloadInterval. Required.
	ClientCAFile string

	// DenylistFile optionally lists client certificates and identities to
	// reject, one per line: SHA-256 fingerprints (a leaf or an issuing CA),
	// "account <account-id>", or "site <account-id>/<id>".
	// Reloaded every TrustReloadInterval.
	DenylistFile string

	// SiteAssertionAudience optionally lets sites authenticate with a
	// bearer token instead of mTLS, e.g. behind a TLS-terminating proxy: a
	// JWT they sign with their certificate's key (see
	// identity.AssertionVerifier). It's the aud the assertions must
	// carry, so use a value unique to this server, such as its public URL.
	// When it's set, client certificates become optional at the TLS handshake
	// and every RPC needs a certificate or an assertion.
	SiteAssertionAudience string

	// SiteCACertFile and SiteCAKeyFile are the issuing CA (PEM) that signs
	// renewed site certificates. Set both to
	// serve certificates.v1.CertificatesService; with neither, it isn't
	// served and the key needn't be online. The CA should chain to a root in
	// ClientCAFile. Rotated files are picked up without a restart.
	SiteCACertFile string
	SiteCAKeyFile  string

	// SiteCertLifetime is how long renewed certificates are valid,
	// capped at the issuing CA's expiry. Defaults to
	// server.DefaultSiteCertLifetime when zero.
	SiteCertLifetime time.Duration

	// TrustReloadInterval is how often ClientCAFile and DenylistFile are
	// re-read. Defaults to identity.DefaultTrustReloadInterval when zero.
	TrustReloadInterval time.Duration

	// RateLimitPerSecond and RateLimitBurst limit how fast each site may
	// call: a site can make RateLimitBurst requests at once, then
	// RateLimitPerSecond a second. Counted per replica, in memory. A
	// RateLimitPerSecond of zero disables the limit.
	RateLimitPerSecond float64
	RateLimitBurst     int

	// Heartbeats receives the heartbeats sites send, which go to each site's
	// workflow on the control plane's worker. Required. Typically a
	// *sitewf.Client.
	Heartbeats heartbeater

	// Reports receives the reports sites send on the tasks delivered to
	// them, which go to each task's workflow on the control plane's worker.
	// Required. Typically a *taskwf.Client.
	Reports reporter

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
		return nil, errors.New("ClientCAFile is required: the data plane authenticates sites by certificate")
	}

	if cfg.Heartbeats == nil {
		return nil, errors.New("config Heartbeats is required: the data plane sends site heartbeats to Temporal")
	}

	if cfg.Reports == nil {
		return nil, errors.New("config Reports is required: the data plane sends sites' task reports to Temporal")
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
	if cfg.SiteAssertionAudience != "" {
		assertions, err = identity.NewAssertionVerifier(trust, cfg.SiteAssertionAudience)
		if err != nil {
			return nil, fmt.Errorf("configuring site assertions: %w", err)
		}
		clientAuth = tls.VerifyClientCertIfGiven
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

	var limit *server.RateLimit
	if cfg.RateLimitPerSecond != 0 {
		limit = &server.RateLimit{PerSecond: cfg.RateLimitPerSecond, Burst: cfg.RateLimitBurst}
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
			Authenticator: identity.NewSiteAuthenticator(assertions, cfg.Logger.WithName("auth")),
			Policy:        policy,
			RateLimit:     limit,
			Register: func(srv grpc.ServiceRegistrar) {
				status.RegisterStatusServiceServer(srv, &StatusService{
					heartbeats: cfg.Heartbeats,
					logger:     cfg.Logger.WithName("status"),
				})
				taskreports.RegisterTaskReportsServiceServer(srv, &TaskReportsService{
					reports: cfg.Reports,
					logger:  cfg.Logger.WithName("taskreports"),
				})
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

// temporalContext derives the context a handler calls Temporal with. It
// leaves the caller time to receive the answer: the call is bounded by
// temporalTimeout and by the caller's remaining deadline less deadlineMargin.
// ok is false when that leaves no time to try, and the handler should fail
// fast; cancel is nil then.
func temporalContext(ctx context.Context) (_ context.Context, cancel context.CancelFunc, ok bool) {
	timeout := temporalTimeout
	if dl, has := ctx.Deadline(); has {
		timeout = min(timeout, time.Until(dl)-deadlineMargin)
	}
	if timeout <= 0 {
		return ctx, nil, false
	}

	ctx, cancel = context.WithTimeout(ctx, timeout)
	return ctx, cancel, true
}
