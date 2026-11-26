// Package storetest runs tests against a real Postgres in a throwaway
// container.
//
// A package that needs a database calls Run from its TestMain, which starts
// one container for the whole test binary. Each test then gets its own empty
// database from NewDatabase, or a migrated store from NewStore, so tests can
// run in parallel without seeing each other's rows. Needs Docker.
package storetest

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/internal/dbq"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// image is the Postgres the tests run against. Keep its major version in
// sync with the dev database in atlas.hcl.
const image = "postgres:17-alpine"

// adminURL connects to the container's default database, which NewDatabase
// uses to create and drop per-test databases. Set by Run.
var adminURL string

// Run starts the Postgres container, runs the tests, and removes the
// container. The return value is the process exit code, meant for os.Exit in
// TestMain.
func Run(m *testing.M) int {
	code, err := run(m)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	return code
}

// CreateAccount adds an active account with a fixed ID to the migrated
// database at databaseURL. store.Store.CreateAccount always picks a random ID,
// but fixtures such as servertest.Issuers map tokens to a known account,
// which has to exist for the store to act on it.
func CreateAccount(t testing.TB, databaseURL, id, name string) {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), databaseURL)
	require.NoError(t, err)
	defer func() { _ = conn.Close(context.Background()) }()

	_, err = dbq.New(conn).CreateAccount(t.Context(), dbq.CreateAccountParams{ID: id, Name: name})
	require.NoError(t, err)
}

// NewDatabase creates an empty database for t and returns its connection
// URL. The database is dropped when t finishes, so close anything connected
// to it in an earlier-registered cleanup or before the test returns.
func NewDatabase(t testing.TB) string {
	t.Helper()
	require.NotEmpty(t, adminURL, "storetest.Run must be called from TestMain")

	name := "test_" + rand.Text()[:16]
	exec(t, fmt.Sprintf("CREATE DATABASE %q", name))
	t.Cleanup(func() {
		exec(t, fmt.Sprintf("DROP DATABASE %q WITH (FORCE)", name))
	})

	u, err := url.Parse(adminURL)
	require.NoError(t, err)
	u.Path = "/" + name

	return u.String()
}

// NewStore opens a store on a new database with every migration applied. The
// store is closed when t finishes.
func NewStore(t testing.TB) *store.Store {
	t.Helper()

	s := OpenStore(t, NewDatabase(t))
	_, err := s.Migrate(t.Context())
	require.NoError(t, err)

	return s
}

// Bootstrap bootstraps s's platform account with a placeholder provider
// (https://platform.invalid), so store.CheckBootstrapped passes. Tests that
// need real platform issuers supply them through an identity.IssuerSource
// instead, or call s.Bootstrap with their own.
func Bootstrap(t testing.TB, s *store.Store) {
	t.Helper()

	_, err := s.Bootstrap(t.Context(), store.IdentityProviderSpec{
		Issuer:           "https://platform.invalid",
		Audience:         "tmprl-connector",
		RequireRoleClaim: true,
		RoleClaims:       []identity.RoleClaim{{Name: "groups", Value: "platform-admins", Role: identity.RoleAdmin}},
	})
	require.NoError(t, err)
}

// OpenStore opens a store on databaseURL without migrating it. The store is
// closed when t finishes.
func OpenStore(t testing.TB, databaseURL string) *store.Store {
	t.Helper()

	s, err := store.Open(t.Context(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(s.Close)

	return s
}

// exec runs a statement against the container's default database. It uses
// a background context because it also runs from cleanups, after t.Context
// is canceled.
func exec(t testing.TB, sql string) {
	t.Helper()

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, adminURL)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()

	_, err = conn.Exec(ctx, sql)
	require.NoError(t, err)
}

// run returns m.Run's exit code, or an error if the container couldn't be
// started or removed.
func run(m *testing.M) (code int, err error) {
	ctx := context.Background()

	ctr, err := postgres.Run(ctx, image, postgres.BasicWaitStrategies())
	if err != nil {
		return 0, fmt.Errorf("starting postgres container: %w", err)
	}
	defer func() {
		if termErr := testcontainers.TerminateContainer(ctr); termErr != nil && err == nil {
			err = fmt.Errorf("removing postgres container: %w", termErr)
		}
	}()

	adminURL, err = ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return 0, fmt.Errorf("getting postgres connection string: %w", err)
	}

	return m.Run(), nil
}
