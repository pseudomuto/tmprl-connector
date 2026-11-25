package db_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/db"
)

func TestMigrations(t *testing.T) {
	t.Parallel()

	entries, err := fs.ReadDir(db.Migrations, ".")
	require.NoError(t, err)
	require.NotEmpty(t, entries)

	for _, e := range entries {
		require.True(t, strings.HasSuffix(e.Name(), ".sql"), "unexpected file %q", e.Name())

		body, err := fs.ReadFile(db.Migrations, e.Name())
		require.NoError(t, err)
		require.Contains(t, string(body), "-- +goose Up", "%s isn't a goose migration", e.Name())
	}
}
