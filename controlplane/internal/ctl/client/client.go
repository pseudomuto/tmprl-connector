package client

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"

	"buf.build/go/protovalidate"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// Dial connects to the control plane's gRPC address over TLS 1.3, trusting the
// system roots plus the PEM bundle at caFile (when not empty). creds supply
// each RPC's token. opts are extra dial options, applied after the others.
//
// Dial sets no per-RPC deadline: creds may run an interactive login under the
// RPC's context, so callers bound their own contexts.
func Dial(target, caFile string, creds credentials.PerRPCCredentials, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("loading system roots: %w", err)
	}

	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("reading CA file: %w", err)
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("CA file %s has no PEM certificates", caFile)
		}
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
