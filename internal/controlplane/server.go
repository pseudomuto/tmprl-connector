package controlplane

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"runtime/debug"
	"time"

	"buf.build/go/protovalidate"
	"github.com/go-logr/logr"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/auth"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/logging"
	grpcprotovalidate "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/protovalidate"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/recovery"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/selector"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"

	"github.com/pseudomuto/tmprl-connector/controlplane/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/sites/v1"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// DefaultShutdownTimeout is how long Serve waits for in-flight RPCs to finish
// before forcing the server to stop.
const DefaultShutdownTimeout = 30 * time.Second

type (
	// Config configures a Server.
	Config struct {
		// CertFile and KeyFile are the server's TLS certificate and private key
		// (PEM). They're reloaded when the files change, so rotated
		// certificates are picked up without a restart.
		CertFile string
		KeyFile  string

		// ClientCAFile is the PEM bundle of root CAs for client certificates.
		// Clients must present a chain of exactly leaf -> account
		// intermediate -> root, where the intermediate carries the account's
		// identity as a tmprl://accounts/<account-id> URI SAN. Several roots
		// can be listed side by side (e.g. during root rotation). Reloaded
		// every TrustReloadInterval.
		ClientCAFile string

		// DeniedIntermediatesFile optionally lists SHA-256 fingerprints of
		// account intermediates to reject, one per line, to cut off an account
		// without rotating the root. Reloaded every TrustReloadInterval.
		DeniedIntermediatesFile string

		// TrustReloadInterval is how often ClientCAFile and
		// DeniedIntermediatesFile are re-read. Defaults to
		// identity.DefaultTrustReloadInterval when zero.
		TrustReloadInterval time.Duration

		// Logger receives RPC logs and recovered panics.
		Logger logr.Logger

		// ShutdownTimeout bounds graceful shutdown. Defaults to
		// DefaultShutdownTimeout when zero.
		ShutdownTimeout time.Duration
	}

	// Server is the control plane gRPC server. It serves the control plane APIs
	// plus the standard gRPC health and reflection services, over mTLS.
	Server struct {
		grpc            *grpc.Server
		health          *health.Server
		certs           *certwatcher.CertWatcher
		trust           *identity.TrustStore
		trustReload     time.Duration
		shutdownTimeout time.Duration
	}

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

	errs := make(chan error, 2)
	go func() {
		if err := s.certs.Start(ctx); err != nil {
			errs <- fmt.Errorf("watching server certificate: %w", err)
		}
	}()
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
			// least this often. This bounds how long an account stays connected
			// after its intermediate is denied: roughly the trust reload
			// interval + MaxConnectionAge + MaxConnectionAgeGrace. gRPC
			// adds +/-10% jitter so clients don't reconnect in lockstep.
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
		return nil, errors.New("CertFile, KeyFile, and ClientCAFile are all required (the server only supports mTLS)")
	}

	certs, err := certwatcher.New(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("loading server certificate: %w", err)
	}

	trust, err := identity.NewTrustStore(cfg.ClientCAFile, cfg.DeniedIntermediatesFile, cfg.Logger.WithName("trust"))
	if err != nil {
		return nil, fmt.Errorf("loading client trust configuration: %w", err)
	}

	validator, err := protovalidate.New()
	if err != nil {
		return nil, fmt.Errorf("creating validator: %w", err)
	}

	baseTLS := &tls.Config{
		MinVersion:       tls.VersionTLS13,
		GetCertificate:   certs.GetCertificate,
		ClientAuth:       tls.RequireAndVerifyClientCert,
		VerifyConnection: trust.VerifyConnection,
	}
	// Per-handshake config so reloaded root CAs apply to new connections.
	tlsConfig := baseTLS.Clone()
	tlsConfig.GetConfigForClient = trust.ConfigForClient(baseTLS)

	logOpts := []logging.Option{
		logging.WithLogOnEvents(logging.FinishCall),
		logging.WithFieldsFromContext(tenantLogFields),
	}

	// Order matters: logging is outermost so it records the final status,
	// including Internal errors produced by recovery. Recovery wraps everything
	// below it. Auth runs before validation so unauthenticated callers learn
	// nothing about the request schema.
	opts := append(tr.serverOptions(),
		grpc.Creds(credentials.NewTLS(tlsConfig)),
		grpc.ChainUnaryInterceptor(
			logging.UnaryServerInterceptor(interceptorLogger(cfg.Logger), logOpts...),
			recovery.UnaryServerInterceptor(recovery.WithRecoveryHandlerContext(recoveryHandler(cfg.Logger))),
			auth.UnaryServerInterceptor(identity.Authenticate),
			selector.UnaryServerInterceptor(requireAdminUnary, selector.MatchFunc(isAdminOnly)),
			grpcprotovalidate.UnaryServerInterceptor(validator),
		),
		grpc.ChainStreamInterceptor(
			logging.StreamServerInterceptor(interceptorLogger(cfg.Logger), logOpts...),
			recovery.StreamServerInterceptor(recovery.WithRecoveryHandlerContext(recoveryHandler(cfg.Logger))),
			auth.StreamServerInterceptor(identity.Authenticate),
			selector.StreamServerInterceptor(requireAdminStream, selector.MatchFunc(isAdminOnly)),
			grpcprotovalidate.StreamServerInterceptor(validator),
		),
	)
	srv := grpc.NewServer(opts...)

	sites.RegisterSitesServiceServer(srv, &SitesService{})
	accounts.RegisterAccountsServiceServer(srv, &AccountsService{})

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
		trustReload:     trustReload,
		shutdownTimeout: shutdownTimeout,
	}, nil
}

// tenantLogFields adds the caller's account, and whether it's an admin, to RPC
// logs so admin calls can be audited. It reads the connection directly because
// the logging interceptor runs before auth puts the tenant in the context.
func tenantLogFields(ctx context.Context) logging.Fields {
	t, err := identity.TenantFromPeer(ctx)
	if err != nil {
		return nil
	}

	return logging.Fields{"account", t.AccountID, "admin", t.Admin}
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

// isAdminOnly reports whether an RPC belongs to a service that only admin
// tenants may call. It matches whole services, so RPCs added to one later are
// covered without changes here.
func isAdminOnly(_ context.Context, c interceptors.CallMeta) bool {
	return c.Service == accounts.AccountsService_ServiceDesc.ServiceName
}

// requireAdminUnary rejects unary RPCs from non-admin tenants. It must run
// after the auth interceptor, which puts the tenant in the context.
func requireAdminUnary(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	if err := identity.RequireAdmin(ctx); err != nil {
		return nil, err
	}

	return handler(ctx, req)
}

// requireAdminStream is requireAdminUnary for streaming RPCs.
func requireAdminStream(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	if err := identity.RequireAdmin(ss.Context()); err != nil {
		return err
	}

	return handler(srv, ss)
}
