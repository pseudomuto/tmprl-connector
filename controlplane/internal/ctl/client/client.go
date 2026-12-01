package client

import (
	"crypto/tls"
	"errors"
	"fmt"

	"buf.build/go/protovalidate"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/internal/roots"
)

// Dial connects to the control plane's gRPC address over TLS 1.3, trusting the
// system roots plus the PEM bundle at caFile (when not empty). creds supply
// each RPC's token and must not be nil. opts are extra dial options, applied
// after the defaults, so one that sets transport credentials would replace the
// TLS config above: callers must not pass transport options.
//
// Dial sets no per-RPC deadline: creds may run an interactive login under the
// RPC's context, so callers bound their own contexts.
func Dial(target, caFile string, creds credentials.PerRPCCredentials, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	if creds == nil {
		return nil, errors.New("dialing the control plane: credentials are required")
	}

	pool, err := roots.Pool(caFile)
	if err != nil {
		return nil, err
	}

	validator, err := protovalidate.New()
	if err != nil {
		return nil, fmt.Errorf("building request validator: %w", err)
	}

	conn, err := grpc.NewClient(target, append([]grpc.DialOption{
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			RootCAs:    pool,
			MinVersion: tls.VersionTLS13,
		})),
		grpc.WithPerRPCCredentials(creds),
		// Chained, so opts can add interceptors that run after validation.
		grpc.WithChainUnaryInterceptor(ValidationInterceptor(validator)),
	}, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("dialing %s: %w", target, err)
	}

	return conn, nil
}
