package controlplane

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"io"
	"net"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/credentials"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// handshakeLogger wraps the server's transport credentials to log failed TLS
// handshakes, which gRPC otherwise only reports at a level its default logger
// drops. Without it, a revoked or expired client is rejected silently.
//
//   - A rejected client certificate (the identity checks or denylist in
//     identity.TrustStore, or standard chain verification such as an expired
//     certificate or unknown CA) is logged at Info with the peer, the reason,
//     and the certificate.
//   - Other failures (e.g. a scanner speaking plain HTTP) are logged at V(1),
//     since they're mostly noise.
//   - A connection closed before the handshake (io.EOF, e.g. a TCP health
//     probe) isn't logged, matching gRPC.
type handshakeLogger struct {
	credentials.TransportCredentials

	logger logr.Logger
}

// ServerHandshake runs the wrapped handshake and logs a failure.
func (h *handshakeLogger) ServerHandshake(rawConn net.Conn) (net.Conn, credentials.AuthInfo, error) {
	conn, info, err := h.TransportCredentials.ServerHandshake(rawConn)
	if err != nil && !errors.Is(err, io.EOF) {
		h.logFailure(rawConn.RemoteAddr(), err)
	}
	return conn, info, err
}

// Clone returns a copy that logs to the same logger.
func (h *handshakeLogger) Clone() credentials.TransportCredentials {
	return &handshakeLogger{TransportCredentials: h.TransportCredentials.Clone(), logger: h.logger}
}

func (h *handshakeLogger) logFailure(peer net.Addr, err error) {
	var leaf *x509.Certificate
	if rejected, ok := errors.AsType[*identity.CertificateRejectedError](err); ok {
		leaf = rejected.Leaf
	} else if verification, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		if len(verification.UnverifiedCertificates) > 0 {
			leaf = verification.UnverifiedCertificates[0]
		}
	} else {
		h.logger.V(1).Info("TLS handshake failed", "peer", peer.String(), "reason", err.Error())
		return
	}

	kv := []any{"peer", peer.String(), "reason", err.Error()}
	if leaf != nil {
		sum := sha256.Sum256(leaf.Raw)
		kv = append(kv,
			"subject", leaf.Subject.CommonName,
			"serial", leaf.SerialNumber.Text(16),
			"fingerprint", hex.EncodeToString(sum[:]),
			"notAfter", leaf.NotAfter,
		)
	}
	h.logger.Info("rejected client certificate", kv...)
}
