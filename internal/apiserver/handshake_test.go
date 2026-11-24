package apiserver_test

import (
	"crypto/tls"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/internal/apiserver"
	"github.com/pseudomuto/tmprl-connector/internal/apiserver/apiservertest"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

// handshakeLogs collects the server's log lines, including V(1).
type handshakeLogs struct {
	mu    sync.Mutex
	lines []string
}

func TestServerLogsRejectedCertificates(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	logs := &handshakeLogs{}
	cfg := env.Config(t)
	cfg.Logger = logs.logger()
	denyFile := filepath.Join(t.TempDir(), "denied.txt")
	require.NoError(t, os.WriteFile(denyFile, []byte("service-account acmeco/acme\n"), 0o600))
	addr := startServer(t, cfg, mtlsPlane(t, env, denyFile))

	t.Run("a denied service account", func(t *testing.T) {
		requireRejected(t, apiservertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t))))

		logs.requireLine(t, `"level"=0`, `"msg"="rejected client certificate"`, `"peer"="127.0.0.1:`,
			`service account \"acmeco/acme\" is denied`, `"subject"="acme"`, `"serial"=`, `"fingerprint"=`, `"notAfter"=`)
	})

	t.Run("an expired certificate", func(t *testing.T) {
		leaf := env.Issuing.IssueExpiredServiceAccount(t, "acmeco", "lapsed")
		requireRejected(t, apiservertest.Dial(t, addr, env.ClientTLS(&leaf)))

		logs.requireLine(t, `"level"=0`, `"msg"="rejected client certificate"`, `expired`, `"subject"="lapsed"`)
	})

	t.Run("a certificate from an untrusted root, sent anyway", func(t *testing.T) {
		other := identitytest.NewRoot(t, "other root").NewIssuingCA(t, "other issuing")
		leaf := other.IssueServiceAccount(t, "acmeco", "stranger")

		// A Go client won't send a certificate the server's CA list doesn't
		// cover; force it, as some other TLS clients do.
		clientTLS := env.ClientTLS(nil)
		clientTLS.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &leaf, nil }
		requireRejected(t, apiservertest.Dial(t, addr, clientTLS))

		logs.requireLine(t, `"level"=0`, `"msg"="rejected client certificate"`, `unknown authority`, `"subject"="stranger"`)
	})
}

func TestServerLogsOtherHandshakeFailuresAtDebug(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	logs := &handshakeLogs{}
	cfg := env.Config(t)
	cfg.Logger = logs.logger()
	addr := startServer(t, cfg, mtlsPlane(t, env, ""))

	// Not TLS at all, as from a scanner.
	conn, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	_, err = conn.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n"))
	require.NoError(t, err)
	_, _ = conn.Read(make([]byte, 64))
	require.NoError(t, conn.Close())

	logs.requireLine(t, `"level"=1`, `"msg"="TLS handshake failed"`, `"peer"="127.0.0.1:`)
	require.Zero(t, logs.count(`"msg"="rejected client certificate"`), "not a certificate rejection")
}

func TestServerDoesNotLogClosedConnections(t *testing.T) {
	t.Parallel()

	env := apiservertest.NewEnv(t)
	logs := &handshakeLogs{}
	cfg := env.Config(t)
	cfg.Logger = logs.logger()
	addr := startServer(t, cfg, mtlsPlane(t, env, ""))

	// Connect and close before any TLS, like a TCP health probe.
	conn, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	require.NoError(t, conn.Close())

	require.Never(t, func() bool {
		return logs.count("handshake") > 0 || logs.count("rejected client certificate") > 0
	}, 200*time.Millisecond, 20*time.Millisecond)
}

func (l *handshakeLogs) logger() logr.Logger {
	return funcr.New(func(_, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, args)
	}, funcr.Options{Verbosity: 1})
}

// count returns how many lines contain substr.
func (l *handshakeLogs) count(substr string) int {
	l.mu.Lock()
	defer l.mu.Unlock()

	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, substr) {
			n++
		}
	}
	return n
}

// requireLine waits for a log line containing every substring in want.
func (l *handshakeLogs) requireLine(t *testing.T, want ...string) {
	t.Helper()

	require.Eventually(t, func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, line := range l.lines {
			if containsAll(line, want) {
				return true
			}
		}
		return false
	}, 2*time.Second, 10*time.Millisecond, "no log line with all of %q", want)
}

func containsAll(s string, subs []string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}

// startServer builds a server for p and runs it for the duration of the test.
func startServer(t *testing.T, cfg apiserver.Config, p apiserver.Plane) string {
	t.Helper()

	srv, err := apiserver.New(cfg, p)
	require.NoError(t, err)
	return apiservertest.Start(t, srv)
}

// requireRejected asserts that an RPC on conn fails at the TLS handshake.
func requireRejected(t *testing.T, conn *grpc.ClientConn) {
	t.Helper()

	_, err := healthpb.NewHealthClient(conn).Check(t.Context(), &healthpb.HealthCheckRequest{})
	require.Equal(t, codes.Unavailable, status.Code(err), "want a failed handshake; error: %v", err)
}
