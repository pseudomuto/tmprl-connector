package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"time"

	"buf.build/go/protovalidate"
	"github.com/go-logr/logr"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/auth"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/logging"
	grpcprotovalidate "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/protovalidate"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/recovery"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// DefaultShutdownTimeout is how long Serve waits for in-flight RPCs to
	// finish before forcing the server to stop. It's under the control
	// plane's stop budget (config.StopTimeout) so a full drain still leaves
	// the other stop hooks time, and under the kubelet's kill.
	DefaultShutdownTimeout = 25 * time.Second

	// DefaultSiteCertLifetime is how long issued site certificates are
	// valid. They're short-lived because sites renew their own.
	DefaultSiteCertLifetime = 24 * time.Hour
)

type (
	// Config is what every API server needs, whichever plane it serves.
	Config struct {
		// CertFile and KeyFile are the server's TLS certificate and private key
		// (PEM). They're reloaded when the files change, so rotated
		// certificates are picked up without a restart.
		CertFile string
		KeyFile  string

		// Logger receives RPC logs, failed handshakes, and recovered panics.
		Logger logr.Logger

		// ShutdownTimeout bounds graceful shutdown. Defaults to
		// DefaultShutdownTimeout when zero.
		ShutdownTimeout time.Duration
	}

	// Plane is what makes one API server differ from another: who may connect,
	// how they're authenticated and authorized, and which services it hosts.
	Plane struct {
		// ClientAuth is the TLS client certificate policy. It must be
		// tls.NoClientCert, tls.VerifyClientCertIfGiven, or
		// tls.RequireAndVerifyClientCert; New rejects the modes that skip
		// chain verification.
		ClientAuth tls.ClientAuthType

		// Trust supplies the root CAs for each handshake and enforces the chain
		// shape, identity, and denylist on client certificates. It's required
		// exactly when ClientAuth verifies client certificates.
		Trust *identity.TrustStore

		// Authenticator identifies the caller of every RPC. Required.
		Authenticator *identity.Authenticator

		// Policy authorizes every authenticated RPC.
		Policy Policy

		// RateLimit limits how fast each authenticated site may call, with an
		// in-memory bucket per site on each replica. Nil, or a PerSecond of
		// zero, means no limit.
		RateLimit *RateLimit

		// Register registers the plane's services. Health and reflection are
		// always registered alongside them.
		Register func(grpc.ServiceRegistrar)

		// Background runs alongside the server until Serve's context ends,
		// e.g. trust reload loops and file watchers. A task returning a non-nil
		// error stops the server with that error.
		Background []func(context.Context) error
	}

	// Server is a gRPC API server: one plane's services plus the standard
	// gRPC health and reflection services, over TLS.
	Server struct {
		grpc            *grpc.Server
		health          *health.Server
		certs           *certwatcher.CertWatcher
		background      []func(context.Context) error
		shutdownTimeout time.Duration
	}
)

// New builds a Server for plane p. It fails if the TLS files are missing or
// invalid, or if p is inconsistent.
func New(cfg Config, p Plane) (*Server, error) {
	return newServer(cfg, p, defaultTransport())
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

	errs := make(chan error, len(s.background)+2)
	go func() {
		if err := s.certs.Start(ctx); err != nil {
			errs <- fmt.Errorf("watching server certificate: %w", err)
		}
	}()
	for _, task := range s.background {
		go func() {
			if err := task(ctx); err != nil {
				errs <- err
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

// validate rejects a plane whose parts don't fit together, so a mistake in
// wiring fails at startup rather than serving with the wrong trust model.
func (p Plane) validate() error {
	switch p.ClientAuth {
	case tls.NoClientCert:
		if p.Trust != nil {
			return errors.New("a trust store needs a ClientAuth that verifies client certificates")
		}
	case tls.VerifyClientCertIfGiven, tls.RequireAndVerifyClientCert:
		if p.Trust == nil {
			return errors.New("verifying client certificates needs a trust store")
		}
	default:
		return fmt.Errorf("unsupported ClientAuth %s: it must be NoClientCert, VerifyClientCertIfGiven, "+
			"or RequireAndVerifyClientCert", p.ClientAuth)
	}

	if p.Authenticator == nil {
		return errors.New("an authenticator is required")
	}
	if p.RateLimit != nil {
		if err := p.RateLimit.validate(); err != nil {
			return err
		}
	}
	return p.Policy.validate()
}

func newServer(cfg Config, p Plane, tr transport) (*Server, error) {
	if cfg.CertFile == "" || cfg.KeyFile == "" {
		return nil, errors.New("CertFile and KeyFile are required (the server only serves TLS)")
	}
	if err := p.validate(); err != nil {
		return nil, fmt.Errorf("invalid plane: %w", err)
	}

	certs, err := certwatcher.New(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("loading server certificate: %w", err)
	}

	validator, err := protovalidate.New()
	if err != nil {
		return nil, fmt.Errorf("creating validator: %w", err)
	}

	baseTLS := &tls.Config{
		MinVersion:     tls.VersionTLS13,
		GetCertificate: certs.GetCertificate,
		ClientAuth:     p.ClientAuth,
	}
	tlsConfig := baseTLS
	if p.Trust != nil {
		baseTLS.VerifyConnection = p.Trust.VerifyConnection
		// Per-handshake config so reloaded root CAs apply to new connections.
		tlsConfig = baseTLS.Clone()
		tlsConfig.GetConfigForClient = p.Trust.ConfigForClient(baseTLS)
	}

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
	//
	// The rate limit follows the policy check, so calls that are
	// unauthenticated or denied never use up a site's tokens, and precedes
	// validation so a flood of invalid requests is limited too.
	unary := []grpc.UnaryServerInterceptor{
		tenantSlotUnary,
		logging.UnaryServerInterceptor(interceptorLogger(cfg.Logger), logOpts...),
		recovery.UnaryServerInterceptor(recovery.WithRecoveryHandlerContext(recoveryHandler(cfg.Logger))),
		auth.UnaryServerInterceptor(recordTenant(p.Authenticator.Authenticate)),
		p.Policy.unaryInterceptor,
	}
	stream := []grpc.StreamServerInterceptor{
		tenantSlotStream,
		logging.StreamServerInterceptor(interceptorLogger(cfg.Logger), logOpts...),
		recovery.StreamServerInterceptor(recovery.WithRecoveryHandlerContext(recoveryHandler(cfg.Logger))),
		auth.StreamServerInterceptor(recordTenant(p.Authenticator.Authenticate)),
		p.Policy.streamInterceptor,
	}
	if p.RateLimit != nil && p.RateLimit.PerSecond > 0 {
		limiter := newSiteLimiter(*p.RateLimit, time.Now)
		unary = append(unary, limiter.unaryInterceptor)
		stream = append(stream, limiter.streamInterceptor)
	}
	unary = append(unary, grpcprotovalidate.UnaryServerInterceptor(validator))
	stream = append(stream, grpcprotovalidate.StreamServerInterceptor(validator))

	opts := append(tr.serverOptions(),
		grpc.Creds(&handshakeLogger{
			TransportCredentials: credentials.NewTLS(tlsConfig),
			logger:               cfg.Logger.WithName("tls"),
		}),
		grpc.ChainUnaryInterceptor(unary...),
		grpc.ChainStreamInterceptor(stream...),
	)
	srv := grpc.NewServer(opts...)

	if p.Register != nil {
		p.Register(srv)
	}
	healthSrv := health.NewServer()
	healthpb.RegisterHealthServer(srv, healthSrv)
	reflection.Register(srv)

	shutdownTimeout := cfg.ShutdownTimeout
	if shutdownTimeout == 0 {
		shutdownTimeout = DefaultShutdownTimeout
	}

	return &Server{
		grpc:            srv,
		health:          healthSrv,
		certs:           certs,
		background:      p.Background,
		shutdownTimeout: shutdownTimeout,
	}, nil
}
