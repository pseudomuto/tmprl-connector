package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	dexapi "github.com/dexidp/dex/api/v2"
	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex/dextest"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// platformIssuer is the platform IdP the bootstrap tests register. Its host
// is passed as an allowed private host, so nothing resolves it.
const platformIssuer = "https://idp.example.com"

// dexFlags are the bootstrap command's --dex-* flag values.
type dexFlags struct {
	addr, issuer, web, ca, cert, key string
}

func TestMain(m *testing.M) {
	// Dex's container wraps Postgres's, which wraps the tests.
	os.Exit(dextest.RunWith(func() int { return storetest.Run(m) }))
}

// runCommand runs the command with args, discarding its help output.
func runCommand(t *testing.T, args ...string) error {
	t.Helper()

	var log logr.Logger
	cmd := newCommand(&log)
	cmd.Writer = io.Discard
	cmd.ErrWriter = io.Discard

	return cmd.Run(t.Context(), append([]string{"controlplane"}, args...))
}

func TestMigrateRequiresADatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "")

	err := runCommand(t, "migrate", "status")

	require.ErrorContains(t, err, "--database-url")
}

func TestServeRequiresAConfigFile(t *testing.T) {
	t.Parallel()

	err := runCommand(t, "serve")

	require.ErrorContains(t, err, "config")
}

func TestUnknownMigrateCommandFails(t *testing.T) {
	t.Parallel()

	err := runCommand(t, "--database-url", "postgres://x", "migrate", "sideways")

	require.Error(t, err)
	require.NotContains(t, err.Error(), "unable to open database")
}

func TestZapFlagsComeBeforeTheSubcommand(t *testing.T) {
	t.Setenv("DATABASE_URL", "")

	err := runCommand(t, "--zap-log-level=debug", "migrate", "status")

	require.ErrorContains(t, err, "--database-url")
}

func TestBootstrapRequiresAnAdminClaim(t *testing.T) {
	t.Parallel()

	args := append(bootstrapArgs("postgres://x", dexFlags{}), "--platform-client-secret", "s3cret")
	err := runCommand(t, args...)

	require.ErrorContains(t, err, "--platform-admin-claim")
}

func TestBootstrapRejectsAMalformedClaim(t *testing.T) {
	t.Parallel()

	for _, claim := range []string{"groups", "=admins", "groups="} {
		t.Run("rejects "+claim, func(t *testing.T) {
			t.Parallel()

			args := append(bootstrapArgs("postgres://x", dexFlags{}),
				"--platform-client-secret", "s3cret",
				"--platform-admin-claim", claim)
			err := runCommand(t, args...)

			require.ErrorContains(t, err, "name=value")
		})
	}
}

func TestBootstrapRequiresTheClientSecret(t *testing.T) {
	t.Setenv("PLATFORM_CLIENT_SECRET", "")

	args := append(bootstrapArgs("postgres://x", dexFlags{}),
		"--platform-admin-claim", "groups=platform-admins")
	err := runCommand(t, args...)

	require.ErrorContains(t, err, "--platform-client-secret")
}

func TestBootstrapRefusesThePlatformIssuerOnTheBrokersHost(t *testing.T) {
	t.Parallel()

	// platformIssuer's host is listed as a private host, but it's also
	// Dex's web host, so Dex would be federated to itself.
	d := flagsFor(dextest.Config(t))
	d.web = platformIssuer + "/auth"
	args := append(bootstrapArgs(migratedDatabase(t), d),
		"--platform-client-secret", "s3cret", "--platform-admin-claim", "groups=platform-admins")

	err := runCommand(t, args...)

	require.ErrorIs(t, err, dex.ErrBrokerIssuer)
}

func TestBootstrapIsIdempotent(t *testing.T) {
	t.Parallel()

	// A Dex of its own, so no other test's platform connector can show up
	// between the runs and the check.
	cfg := dextest.Isolated(t)
	url := migratedDatabase(t)
	base := append(bootstrapArgs(url, flagsFor(cfg)), "--platform-client-secret", "s3cret")

	require.NoError(t, runCommand(t, slices.Concat(base,
		[]string{"--platform-admin-claim", "groups=platform-admins"})...))
	require.NoError(t, runCommand(t, slices.Concat(base, []string{
		"--platform-admin-claim", "groups=ops",
		"--platform-admin-claim", "email=root@example.com",
	})...))

	client, err := dex.Dial(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	conns, err := client.ListConnectors(t.Context(), identity.PlatformAccountID)
	require.NoError(t, err)
	require.Len(t, conns, 1, "bootstrapping again replaces the connector")
	require.Equal(t, "platform.bootstrap", conns[0].ID)
	require.Equal(t, dex.ConnectorSpec{
		Name: "Platform",
		OIDC: dex.OIDCConnector{
			Issuer:               platformIssuer,
			ClientID:             "tmprl",
			Scopes:               []string{"openid", "profile", "email", "groups"},
			InsecureEnableGroups: true,
		},
		RequireRoleClaim: true,
		RoleClaims: []identity.RoleClaim{
			{Name: "groups", Value: "ops", Role: identity.RoleAdmin},
			{Name: "email", Value: "root@example.com", Role: identity.RoleAdmin},
		},
	}, conns[0].Spec)

	allowed, ok, err := client.AllowedConnectors(t.Context(), identity.PlatformAccountID)
	require.NoError(t, err)
	require.True(t, ok, "the platform account has a client")
	require.Equal(t, []string{"platform.bootstrap"}, allowed)

	require.NoError(t, storetest.OpenStore(t, url).CheckBootstrapped(t.Context()))
}

func TestBootstrapReadsTheClientSecretFromTheEnvironment(t *testing.T) {
	t.Setenv("PLATFORM_CLIENT_SECRET", "from-the-env")

	args := append(bootstrapArgs(migratedDatabase(t), flagsFor(dextest.Config(t))),
		"--platform-admin-claim", "groups=platform-admins")
	require.NoError(t, runCommand(t, args...))

	resp, err := dextest.RawClient(t).ListConnectors(t.Context(), &dexapi.ListConnectorReq{})
	require.NoError(t, err)

	var config []byte
	for _, c := range resp.GetConnectors() {
		if c.GetId() == "platform.bootstrap" {
			config = c.GetConfig()
		}
	}
	require.NotNil(t, config, "Dex has the platform connector")

	var got struct {
		ClientSecret string `json:"clientSecret"`
	}
	require.NoError(t, json.Unmarshal(config, &got))
	require.Equal(t, "from-the-env", got.ClientSecret)
}

func TestBootstrapGivesUpOnADexThatNeverAnswers(t *testing.T) {
	t.Parallel()

	st := storetest.OpenStore(t, migratedDatabase(t))
	spec := dex.ConnectorSpec{
		Name: "Platform",
		OIDC: dex.OIDCConnector{
			Issuer:       "https://idp.platform.example.com",
			ClientID:     "tmprl",
			ClientSecret: "s3cret",
		},
		RequireRoleClaim: true,
		RoleClaims:       []identity.RoleClaim{{Name: "groups", Value: "ops", Role: identity.RoleAdmin}},
	}

	// The deadline only keeps a regression from hanging the test.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	start := time.Now()
	err := bootstrap(ctx, st, dextest.Hung(t), spec, 200*time.Millisecond)
	elapsed := time.Since(start)

	require.Less(t, elapsed, 2*time.Second, "bootstrap waited for the caller's deadline: %v", err)
	require.ErrorContains(t, err, "no answer from Dex within 200ms")

	// The lock's transaction ended with the run, so the platform account
	// isn't stuck behind it.
	lockCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	require.NoError(t, st.WithAccount(lockCtx, identity.PlatformAccountID, true,
		func(context.Context) error { return nil }))
}

// flagsFor returns the --dex-* flag values that reach the Dex cfg names.
func flagsFor(cfg dex.Config) dexFlags {
	return dexFlags{
		addr: cfg.Addr, issuer: cfg.Issuer, web: cfg.WebURL, ca: cfg.CAFile, cert: cfg.CertFile, key: cfg.KeyFile,
	}
}

// bootstrapArgs returns the bootstrap command's arguments for databaseURL
// and Dex, without a client secret or admin claims. Zero dexFlags get
// placeholders, for tests that fail before dialing Dex.
func bootstrapArgs(databaseURL string, d dexFlags) []string {
	if d == (dexFlags{}) {
		d = dexFlags{
			addr: "dex:5557", issuer: "https://dex.example.com", web: "https://dex.tmprl-system.svc:5554/auth",
			ca: "ca.pem", cert: "c.pem", key: "k.pem",
		}
	}

	return []string{
		"--database-url", databaseURL, "bootstrap",
		"--platform-issuer", platformIssuer,
		"--platform-client-id", "tmprl",
		"--dex-grpc-addr", d.addr,
		"--dex-issuer", d.issuer,
		"--dex-web-url", d.web,
		"--dex-ca-file", d.ca,
		"--dex-cert-file", d.cert,
		"--dex-key-file", d.key,
		"--dex-allowed-private-host", strings.TrimPrefix(platformIssuer, "https://"),
	}
}

// migratedDatabase returns the URL of a new, fully migrated database.
func migratedDatabase(t *testing.T) string {
	t.Helper()

	url := storetest.NewDatabase(t)
	_, err := storetest.OpenStore(t, url).Migrate(t.Context())
	require.NoError(t, err)

	return url
}

func TestWorkerRequiresAConfigFile(t *testing.T) {
	t.Parallel()

	err := runCommand(t, "worker")

	require.ErrorContains(t, err, "config")
}
