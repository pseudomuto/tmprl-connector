package apiserver_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/pseudomuto/tmprl-connector/internal/apiserver"
	"github.com/pseudomuto/tmprl-connector/internal/apiserver/apiservertest"
)

// Denylisting an account only affects new handshakes, so MaxConnectionAge is
// what forces an already-connected account to reconnect and get rejected. These
// tests use the same established connection before and after the denial.
func TestDeniedAccountLosesEstablishedConnection(t *testing.T) {
	t.Parallel()

	const tick = 20 * time.Millisecond

	t.Run("connections are cut off once they age out", func(t *testing.T) {
		t.Parallel()

		aging := func(cfg apiserver.Config, p apiserver.Plane) (*apiserver.Server, error) {
			return apiserver.NewWithConnectionAge(cfg, p, 300*time.Millisecond, 100*time.Millisecond)
		}

		check, deny := startDenyableServer(t, aging)
		require.NoError(t, check(), "account should be accepted before it's denied")

		deny()
		require.Eventually(t, func() bool { return check() != nil }, 5*time.Second, tick)
	})

	t.Run("without aging, the established connection outlives the denial", func(t *testing.T) {
		t.Parallel()

		check, deny := startDenyableServer(t, apiserver.New)
		require.NoError(t, check())

		deny()
		require.Never(t, func() bool { return check() != nil }, time.Second, tick)
	})
}

// startDenyableServer runs a server built by newServer with one account client
// connection. It returns a function making a health check on that single
// connection, and one that denies the account.
func startDenyableServer(
	t *testing.T,
	newServer func(apiserver.Config, apiserver.Plane) (*apiserver.Server, error),
) (check func() error, deny func()) {
	t.Helper()

	env := apiservertest.NewEnv(t)
	denyFile := filepath.Join(t.TempDir(), "denied.txt")
	require.NoError(t, os.WriteFile(denyFile, nil, 0o600))

	cfg := env.Config(t)
	cfg.ShutdownTimeout = time.Second
	srv, err := newServer(cfg, mtlsPlane(t, env, denyFile))
	require.NoError(t, err)
	addr := apiservertest.Start(t, srv)

	client := healthpb.NewHealthClient(apiservertest.Dial(t, addr, env.ClientTLS(env.AccountClient(t))))
	check = func() error {
		_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{})
		return err
	}
	deny = func() {
		require.NoError(t, os.WriteFile(denyFile, []byte("account acmeco\n"), 0o600))
	}
	return check, deny
}
