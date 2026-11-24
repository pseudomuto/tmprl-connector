package apiserver

import (
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"
)

// transport holds the gRPC connection limits. They aren't configurable yet;
// New always uses defaultTransport, and tests use shorter values via
// newServer.
type transport struct {
	keepalive            keepalive.ServerParameters
	keepalivePolicy      keepalive.EnforcementPolicy
	maxConcurrentStreams uint32
	handshakeTimeout     time.Duration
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
			// Forces clients to reconnect at least this often. On a plane that
			// verifies client certificates, reconnecting re-runs the TLS
			// checks, which bounds how long a client stays connected after
			// it's denied: roughly the trust reload interval +
			// MaxConnectionAge + MaxConnectionAgeGrace. On every plane, bearer
			// tokens and assertions are checked per RPC, but a stream
			// outlives its token by up to this long. gRPC adds +/-10% jitter
			// so clients don't reconnect in lockstep.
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
