package store_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Run(m))
}

func TestMigrate(t *testing.T) {
	t.Parallel()

	s := storetest.OpenStore(t, storetest.NewDatabase(t))

	require.ErrorIs(t, s.CheckSchema(t.Context()), store.ErrSchemaOutdated,
		"a fresh database is behind the binary")

	applied, err := s.Migrate(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, applied)
	require.NoError(t, s.CheckSchema(t.Context()))

	applied, err = s.Migrate(t.Context())
	require.NoError(t, err)
	require.Empty(t, applied, "migrating an up-to-date database applies nothing")
}

func TestMigrateWaitsForTheMigrationLock(t *testing.T) {
	t.Parallel()

	url := storetest.NewDatabase(t)
	s := storetest.OpenStore(t, url)

	// Stand in for another migration job holding the lock.
	conn, err := pgx.Connect(t.Context(), url)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	_, err = conn.Exec(t.Context(), "SELECT pg_advisory_lock($1)", store.MigrationLockID)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, err := s.Migrate(t.Context())
		done <- err
	}()

	require.Never(t, func() bool { return len(done) > 0 }, 300*time.Millisecond, 20*time.Millisecond,
		"Migrate ran while another job held the migration lock")

	_, err = conn.Exec(t.Context(), "SELECT pg_advisory_unlock($1)", store.MigrationLockID)
	require.NoError(t, err)

	require.Eventually(t, func() bool { return len(done) > 0 }, 10*time.Second, 20*time.Millisecond)
	require.NoError(t, <-done)
	require.NoError(t, s.CheckSchema(t.Context()))
}
