package controlplane

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"buf.build/go/protovalidate"
	"github.com/go-logr/logr"
	grpcmiddleware "github.com/grpc-ecosystem/go-grpc-middleware/v2"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/auth"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/logging"
	grpcprotovalidate "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/protovalidate"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/recovery"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/reflection"
	reflectionv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	reflectionv1alpha "google.golang.org/grpc/reflection/grpc_reflection_v1alpha"
	"google.golang.org/grpc/status"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"

	"github.com/pseudomuto/tmprl-connector/controlplane/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/serviceaccounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// DefaultShutdownTimeout is how long Serve waits for in-flight RPCs to
	// finish before forcing the server to stop.
	DefaultShutdownTimeout = 30 * time.Second

	// DefaultServiceAccountCertLifetime is how long issued service account
	// certificates are valid. They're short-lived because service accounts
	// renew their own.
	DefaultServiceAccountCertLifetime = 24 * time.Hour
)

// methodRules holds per-method access rules for tenant-scoped services whose
// RPCs need more than an account, keyed by service and then full method name.
var methodRules = map[string]map[string]func(context.Context) error{
	serviceaccounts.ServiceAccountsService_ServiceDesc.ServiceName: {
		serviceaccounts.ServiceAccountsService_IssueCertificate_FullMethodName: identity.RequireAccountAdmin,
		serviceaccounts.ServiceAccountsService_RenewCertificate_FullMethodName: identity.RequireServiceAccount,
	},
}

type (
	// Config configures a Server.
	Config struct {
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
		// DefaultServiceAccountCertLifetime when zero.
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
		// DefaultShutdownTimeout when zero.
		ShutdownTimeout time.Duration
	}

	// Server is the control plane gRPC server. It serves the control plane APIs
	// plus the standard gRPC health and reflection services, over TLS.
	Server struct {
		grpc            *grpc.Server
		health          *health.Server
		certs           *certwatcher.CertWatcher
		trust           *identity.TrustStore
		issuers         *identity.IssuerStore       // nil when bearer tokens are off
		saIssuer        *identity.CertificateIssuer // nil when issuance is off
		trustReload     time.Duration
		shutdownTimeout time.Duration
	}

	// tenantSlot carries the authenticated tenant out to the logging
	// interceptor, which wraps auth and so never sees the context auth
	// returns. It's an atomic pointer because it's written and read on
	// different interceptor layers of the same call.
	tenantSlot = atomic.Pointer[identity.Tenant]

	tenantSlotKey struct{}

	// transport holds the gRPC connection limits. They aren't configurable yet;
	// NewServer always uses defaultTransport, and tests use shorter values via
	// newServer.
	transport struct {
		keepalive            keepalive.ServerParameters
		keepalivePolicy      keepalive.EnforcementPolicy
		maxConcurrentStreams uint32
		handshakeTimeout     time.Duration
	}
)

// NewServer builds a Server from cfg. It fails if the TLS files are missing or
// invalid.
func NewServer(cfg Config) (*Server, error) {
	return newServer(cfg, defaultTransport())
}

// Serve accepts connections on lis until ctx is canceled, then shuts down
// gracefully: health checks report NOT_SERVING, new RPCs are refused, and
// in-flight RPCs get up to the shutdown timeout to finish before the server is
// stopped forcefully.
//
// It returns nil after a shutdown triggered by ctx, or the error that stopped
// the server otherwise.
func (s *Server) Serve(ctx context.Context, lis net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	go s.trust.Run(ctx, s.trustReload)
	if s.issuers != nil {
		go s.issuers.Run(ctx, s.trustReload)
	}

	errs := make(chan error, 3)
	go func() {
		if err := s.certs.Start(ctx); err != nil {
			errs <- fmt.Errorf("watching server certificate: %w", err)
		}
	}()
	if s.saIssuer != nil {
		go func() {
			if err := s.saIssuer.Start(ctx); err != nil {
				errs <- fmt.Errorf("watching service account issuing CA: %w", err)
			}
		}()
	}
	go func() {
		// Serve only returns nil after Stop/GracefulStop, which only happens in
		// s.stop below.
		if err := s.grpc.Serve(lis); err != nil {
			errs <- fmt.Errorf("serving gRPC: %w", err)
		}
	}()

	select {
	case <-ctx.Done():
		s.stop()
		return nil
	case err := <-errs:
		s.grpc.Stop()
		return err
	}
}

func (s *Server) stop() {
	s.health.Shutdown()

	done := make(chan struct{})
	go func() {
		s.grpc.GracefulStop()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(s.shutdownTimeout):
		s.grpc.Stop()
		<-done
	}
}

func (t transport) serverOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.KeepaliveParams(t.keepalive),
		grpc.KeepaliveEnforcementPolicy(t.keepalivePolicy),
		grpc.MaxConcurrentStreams(t.maxConcurrentStreams),
		grpc.ConnectionTimeout(t.handshakeTimeout),
	}
}

func defaultTransport() transport {
	return transport{
		keepalive: keepalive.ServerParameters{
			// Forces clients to reconnect, and so re-run the TLS checks, at
			// least this often. This bounds how long a client stays connected
			// after it's denied: roughly the trust reload
			// interval + MaxConnectionAge + MaxConnectionAgeGrace. gRPC
			// adds +/-10% jitter so clients don't reconnect in lockstep.
			// Bearer tokens and assertions are checked on every RPC instead,
			// but a stream outlives its token by up to this long.
			MaxConnectionAge:      15 * time.Minute,
			MaxConnectionAgeGrace: 30 * time.Second, // lets in-flight RPCs finish before an aged-out connection closes
			MaxConnectionIdle:     15 * time.Minute,
			Time:                  2 * time.Minute,  // ping idle clients to detect dead peers...
			Timeout:               20 * time.Second, // ...and drop them if the ping isn't acknowledged
		},
		keepalivePolicy: keepalive.EnforcementPolicy{
			// Clients may send keepalive pings (even with no active RPCs), but
			// no more than once a minute. Faster pingers get disconnected
			// (GOAWAY "too_many_pings"), so one tenant can't burn server
			// resources.
			MinTime:             time.Minute,
			PermitWithoutStream: true,
		},
		maxConcurrentStreams: 100,
		// gRPC's default is 120s; a client that connects and stalls the
		// handshake shouldn't hold resources that long.
		handshakeTimeout: 10 * time.Second,
	}
}

func newServer(cfg Config, tr transport) (*Server, error) {
	if cfg.CertFile == "" || cfg.KeyFile == "" || cfg.ClientCAFile == "" {
		return nil, errors.New("CertFile, KeyFile, and ClientCAFile are all required (the server only serves TLS)")
	}

	certs, err := certwatcher.New(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("loading server certificate: %w", err)
	}

	trust, err := identity.NewTrustStore(cfg.ClientCAFile, cfg.DenylistFile, cfg.Logger.WithName("trust"))
	if err != nil {
		return nil, fmt.Errorf("loading client trust configuration: %w", err)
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
	}
	var assertions *identity.AssertionVerifier
	if cfg.ServiceAccountAssertionAudience != "" {
		assertions, err = identity.NewAssertionVerifier(trust, cfg.ServiceAccountAssertionAudience)
		if err != nil {
			return nil, fmt.Errorf("configuring service account assertions: %w", err)
		}
		clientAuth = tls.VerifyClientCertIfGiven
	}
	authn := identity.NewAuthenticator(issuers, assertions)

	saIssuer, err := newServiceAccountIssuer(cfg)
	if err != nil {
		return nil, err
	}

	validator, err := protovalidate.New()
	if err != nil {
		return nil, fmt.Errorf("creating validator: %w", err)
	}

	baseTLS := &tls.Config{
		MinVersion:       tls.VersionTLS13,
		GetCertificate:   certs.GetCertificate,
		ClientAuth:       clientAuth,
		VerifyConnection: trust.VerifyConnection,
	}
	// Per-handshake config so reloaded root CAs apply to new connections.
	tlsConfig := baseTLS.Clone()
	tlsConfig.GetConfigForClient = trust.ConfigForClient(baseTLS)

	logOpts := []logging.Option{
		logging.WithLogOnEvents(logging.FinishCall),
		logging.WithFieldsFromContext(tenantLogFields),
	}

	// Order matters: the tenant slot is outermost so the logging interceptor
	// can see the tenant that auth (further in) records in it. Logging is next
	// so it records the final status, including Internal errors produced by
	// recovery. Recovery wraps everything below it. Auth runs before
	// validation so unauthenticated callers learn nothing about the request
	// schema.
	authFunc := recordTenant(authn.Authenticate)
	opts := append(tr.serverOptions(),
		grpc.Creds(&handshakeLogger{
			TransportCredentials: credentials.NewTLS(tlsConfig),
			logger:               cfg.Logger.WithName("tls"),
		}),
		grpc.ChainUnaryInterceptor(
			tenantSlotUnary,
			logging.UnaryServerInterceptor(interceptorLogger(cfg.Logger), logOpts...),
			recovery.UnaryServerInterceptor(recovery.WithRecoveryHandlerContext(recoveryHandler(cfg.Logger))),
			auth.UnaryServerInterceptor(authFunc),
			authorizeUnary,
			grpcprotovalidate.UnaryServerInterceptor(validator),
		),
		grpc.ChainStreamInterceptor(
			tenantSlotStream,
			logging.StreamServerInterceptor(interceptorLogger(cfg.Logger), logOpts...),
			recovery.StreamServerInterceptor(recovery.WithRecoveryHandlerContext(recoveryHandler(cfg.Logger))),
			auth.StreamServerInterceptor(authFunc),
			authorizeStream,
			grpcprotovalidate.StreamServerInterceptor(validator),
		),
	)
	srv := grpc.NewServer(opts...)

	sites.RegisterSitesServiceServer(srv, &SitesService{})
	accounts.RegisterAccountsServiceServer(srv, &AccountsService{})
	if saIssuer != nil {
		serviceaccounts.RegisterServiceAccountsServiceServer(srv, &ServiceAccountsService{
			issuer: saIssuer,
			trust:  trust,
			logger: cfg.Logger.WithName("serviceaccounts"),
		})
	}

	healthSrv := health.NewServer()
	healthpb.RegisterHealthServer(srv, healthSrv)
	reflection.Register(srv)

	shutdownTimeout := cfg.ShutdownTimeout
	if shutdownTimeout == 0 {
		shutdownTimeout = DefaultShutdownTimeout
	}
	trustReload := cfg.TrustReloadInterval
	if trustReload == 0 {
		trustReload = identity.DefaultTrustReloadInterval
	}

	return &Server{
		grpc:            srv,
		health:          healthSrv,
		certs:           certs,
		trust:           trust,
		issuers:         issuers,
		saIssuer:        saIssuer,
		trustReload:     trustReload,
		shutdownTimeout: shutdownTimeout,
	}, nil
}

// tenantLogFields adds the caller's account, principal, and roles to RPC logs
// so changes can be attributed and admin calls audited. The logging
// interceptor runs outside auth, so it can't see the tenant auth puts in the
// context; instead it reads the tenantSlot auth fills in. It's evaluated
// again when the call finishes, by which point auth has run.
func tenantLogFields(ctx context.Context) logging.Fields {
	slot, ok := ctx.Value(tenantSlotKey{}).(*tenantSlot)
	if !ok {
		return nil
	}
	t := slot.Load()
	if t == nil {
		return nil
	}

	return logging.Fields{
		"account", t.AccountID,
		"principalKind", string(t.Principal.Kind),
		"principal", t.Principal.Name,
		"roles", t.Roles.String(),
	}
}

// interceptorLogger adapts a logr.Logger to the go-grpc-middleware logging
// interface.
func interceptorLogger(l logr.Logger) logging.Logger {
	return logging.LoggerFunc(func(_ context.Context, lvl logging.Level, msg string, fields ...any) {
		l := l.WithValues(fields...)
		switch lvl {
		case logging.LevelDebug:
			l.V(1).Info(msg)
		case logging.LevelError:
			l.Error(nil, msg)
		default:
			l.Info(msg)
		}
	})
}

// recoveryHandler logs a recovered panic with its stack and returns a generic
// Internal error, so panic details never reach clients.
func recoveryHandler(l logr.Logger) recovery.RecoveryHandlerFuncContext {
	return func(_ context.Context, p any) error {
		l.Error(fmt.Errorf("%v", p), "recovered from panic in gRPC handler", "stack", string(debug.Stack()))
		return status.Error(codes.Internal, "internal error")
	}
}

// authorize applies the per-service access rule to an authenticated RPC:
//
//   - Global-admin-only services (see isGlobalAdminOnly) need a global admin.
//   - Health and reflection only need authentication, so every tenant,
//     including a global admin with no account, can use them.
//   - Everything else is tenant-scoped and needs an account. That's the
//     default, so a new service is tenant-scoped unless listed above.
//
// It must run after the auth interceptor, which puts the tenant in the
// context. The identity checks fail closed if it doesn't.
func authorize(ctx context.Context, fullMethod string) error {
	service, _, _ := strings.Cut(strings.TrimPrefix(fullMethod, "/"), "/")
	switch {
	case isGlobalAdminOnly(service):
		return identity.RequireGlobalAdmin(ctx)
	case isInfrastructure(service):
		return nil
	}

	if err := identity.RequireAccount(ctx); err != nil {
		return err
	}
	return authorizeMethod(ctx, service, fullMethod)
}

// authorizeMethod applies per-method rules on top of a tenant-scoped
// service's account check. A service with per-method rules must have one for
// every method: an RPC added to it later is denied until it gets one, rather
// than being open to every account member.
func authorizeMethod(ctx context.Context, service, fullMethod string) error {
	rules, ok := methodRules[service]
	if !ok {
		return nil
	}

	rule, ok := rules[fullMethod]
	if !ok {
		return status.Errorf(codes.PermissionDenied, "%s has no access rule", fullMethod)
	}

	return rule(ctx)
}

// isGlobalAdminOnly reports whether service only allows global admins. It
// matches whole services, so RPCs added to one later are covered without
// changes here.
func isGlobalAdminOnly(service string) bool {
	return service == accounts.AccountsService_ServiceDesc.ServiceName
}

// isInfrastructure reports whether service is one of the standard gRPC
// services the server hosts alongside the control plane APIs.
func isInfrastructure(service string) bool {
	switch service {
	case healthpb.Health_ServiceDesc.ServiceName,
		reflectionv1.ServerReflection_ServiceDesc.ServiceName,
		reflectionv1alpha.ServerReflection_ServiceDesc.ServiceName:
		return true
	default:
		return false
	}
}

// authorizeUnary runs authorize for unary RPCs.
func authorizeUnary(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	if err := authorize(ctx, info.FullMethod); err != nil {
		return nil, err
	}

	return handler(ctx, req)
}

// authorizeStream runs authorize for streaming RPCs.
func authorizeStream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	if err := authorize(ss.Context(), info.FullMethod); err != nil {
		return err
	}

	return handler(srv, ss)
}

// recordTenant wraps an AuthFunc so the tenant it authenticates is also
// recorded in the request's tenantSlot, for tenantLogFields.
func recordTenant(authenticate auth.AuthFunc) auth.AuthFunc {
	return func(ctx context.Context) (context.Context, error) {
		ctx, err := authenticate(ctx)
		if err != nil {
			return nil, err
		}

		if slot, ok := ctx.Value(tenantSlotKey{}).(*tenantSlot); ok {
			if t, ok := identity.TenantFromContext(ctx); ok {
				slot.Store(&t)
			}
		}

		return ctx, nil
	}
}

// tenantSlotUnary gives each unary RPC an empty tenantSlot.
func tenantSlotUnary(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	return handler(context.WithValue(ctx, tenantSlotKey{}, new(tenantSlot)), req)
}

// tenantSlotStream gives each streaming RPC an empty tenantSlot.
func tenantSlotStream(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	ctx := context.WithValue(ss.Context(), tenantSlotKey{}, new(tenantSlot))
	return handler(srv, &grpcmiddleware.WrappedServerStream{ServerStream: ss, WrappedContext: ctx})
}

// newServiceAccountIssuer builds the service account certificate issuer from
// cfg, or returns nil when issuance isn't configured.
func newServiceAccountIssuer(cfg Config) (*identity.CertificateIssuer, error) {
	if (cfg.ServiceAccountCACertFile == "") != (cfg.ServiceAccountCAKeyFile == "") {
		return nil, errors.New("ServiceAccountCACertFile and ServiceAccountCAKeyFile must be set together")
	}
	if cfg.ServiceAccountCACertFile == "" {
		return nil, nil
	}

	lifetime := cfg.ServiceAccountCertLifetime
	if lifetime == 0 {
		lifetime = DefaultServiceAccountCertLifetime
	}

	issuer, err := identity.NewCertificateIssuer(cfg.ServiceAccountCACertFile, cfg.ServiceAccountCAKeyFile, lifetime)
	if err != nil {
		return nil, fmt.Errorf("loading service account issuing CA: %w", err)
	}

	return issuer, nil
}
