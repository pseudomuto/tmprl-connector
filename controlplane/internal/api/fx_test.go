package api_test

import (
	"net"
	"net/http"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/api/serviceaccounts/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/api"
	cpconfig "github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

func TestModuleServesTheAPIAndHealthChecks(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	issuers := servertest.NewIssuers(t)
	cfg := moduleConfig(t, env, issuers)

	app := fxtest.New(t, moduleDeps(t, cfg), api.Module)
	app.RequireStart()
	t.Cleanup(app.RequireStop)

	client := accounts.NewAccountsServiceClient(servertest.Dial(t, cfg.Listener.Addr, env.ClientTLS(nil)))
	_, err := client.Create(servertest.TokenContext(t, issuers.GlobalAdmin(t)), &accounts.CreateRequest{Name: "Acme"})
	require.NoError(t, err)

	resp, err := http.Get("http://" + cfg.Health.Addr + "/readyz")
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestModuleFailsToStartWhenAPortIsTaken(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		take    func(*cpconfig.Config) string // returns the address it took
		wantMsg string
	}{
		{name: "the API port", take: func(c *cpconfig.Config) string { return c.Listener.Addr }, wantMsg: "listening on"},
		{
			name:    "the health port",
			take:    func(c *cpconfig.Config) string { return c.Health.Addr },
			wantMsg: "listening for health checks on",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := moduleConfig(t, servertest.NewEnv(t), servertest.NewIssuers(t))
			taken, err := net.Listen("tcp", tt.take(cfg))
			require.NoError(t, err)
			t.Cleanup(func() { _ = taken.Close() })

			app := fxtest.New(t, moduleDeps(t, cfg), api.Module)
			err = app.Start(t.Context())

			require.ErrorContains(t, err, tt.wantMsg)
			require.ErrorContains(t, err, tt.take(cfg))
		})
	}
}

func TestModuleStopsServingWhenTheAppStops(t *testing.T) {
	t.Parallel()

	cfg := moduleConfig(t, servertest.NewEnv(t), servertest.NewIssuers(t))
	app := fxtest.New(t, moduleDeps(t, cfg), api.Module)
	app.RequireStart()
	app.RequireStop()

	for _, addr := range []string{cfg.Listener.Addr, cfg.Health.Addr} {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			_ = conn.Close()
		}
		require.Error(t, err, "%s still accepts connections after the app stopped", addr)
	}
}

func TestModuleServesServiceAccountsOnlyWithAnIssuingCA(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		withCA   bool
		wantCode codes.Code
	}{
		{name: "with a serviceAccounts block, issuance is served", withCA: true, wantCode: codes.OK},
		{name: "without one, it isn't", withCA: false, wantCode: codes.Unimplemented},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := servertest.NewEnv(t)
			issuers := servertest.NewIssuers(t)
			cfg := moduleConfig(t, env, issuers)
			if tt.withCA {
				certFile, keyFile := env.IssuingCAFiles(t)
				cfg.ServiceAccounts = &cpconfig.ServiceAccounts{CACert: certFile, CAKey: keyFile}
			}

			app := fxtest.New(t, moduleDeps(t, cfg), api.Module)
			app.RequireStart()
			t.Cleanup(app.RequireStop)

			csr, _ := identitytest.NewCSR(t)
			_, err := serviceaccounts.NewServiceAccountsServiceClient(servertest.Dial(t, cfg.Listener.Addr, env.ClientTLS(nil))).
				IssueCertificate(servertest.TokenContext(t, issuers.AccountAdmin(t)),
					&serviceaccounts.IssueCertificateRequest{Name: "ci", Csr: csr})

			require.Equal(t, tt.wantCode, status.Code(err), "err: %v", err)
		})
	}
}

// moduleConfig returns a config for api.Module serving on free local ports,
// with env's server certificate and issuers' OIDC issuers. The issuers'
// TLS certificates go in a CA file, the way the module trusts them.
func moduleConfig(t *testing.T, env *servertest.Env, issuers *servertest.Issuers) *cpconfig.Config {
	t.Helper()

	return &cpconfig.Config{
		Listener: cpconfig.Listener{Addr: freeAddr(t), KeyFile: env.ServerKeyFile, CertFile: env.ServerCertFile},
		Health:   cpconfig.Listener{Addr: freeAddr(t)},
		OIDC:     cpconfig.OIDC{IssuersFile: issuers.File, CAFile: issuers.CAFile(t)},
	}
}

// moduleDeps supplies what api.Module needs from the rest of the app: cfg,
// a store on a new migrated database, and a test logger.
func moduleDeps(t *testing.T, cfg *cpconfig.Config) fx.Option {
	t.Helper()

	return fx.Options(
		fx.NopLogger,
		fx.Supply(cfg, storetest.NewStore(t)),
		fx.Provide(func() logr.Logger { return testr.New(t) }),
	)
}

// freeAddr returns a local address with a port that was free a moment ago.
func freeAddr(t *testing.T) string {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()
	require.NoError(t, lis.Close())

	return addr
}
