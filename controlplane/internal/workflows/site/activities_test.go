package site_test

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store/storetest"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/workflows/site"
	"github.com/pseudomuto/tmprl-connector/internal/temporal/sitewf"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Run(m))
}

func TestSiteExists(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	_, err = s.CreateSite(t.Context(), acct.ID, "gcp-1", "")
	require.NoError(t, err)

	a := &site.Activities{Store: s}

	tests := []struct {
		name   string
		siteID string
		want   bool
	}{
		{name: "an existing site exists", siteID: "gcp-1", want: true},
		{name: "a missing site doesn't exist", siteID: "gcp-2", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := a.SiteExists(t.Context(), acct.ID, tt.siteID)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestRecordSiteStatus(t *testing.T) {
	t.Parallel()

	s := storetest.NewStore(t)
	acct, err := s.CreateAccount(t.Context(), "Acme")
	require.NoError(t, err)
	_, err = s.CreateSite(t.Context(), acct.ID, "gcp-1", "")
	require.NoError(t, err)

	a := &site.Activities{Store: s}
	st := store.SiteStatus{
		LastContactAt:   time.Now().UTC().Truncate(time.Microsecond),
		OperatorVersion: "v1.2.3",
		TasksEnabled:    true,
		AllowedImages:   []string{"ghcr.io/acme/*"},
	}

	t.Run("an existing site's status is recorded", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, a.RecordSiteStatus(t.Context(), acct.ID, "gcp-1", st))

		got, err := s.GetSite(t.Context(), acct.ID, "gcp-1")
		require.NoError(t, err)
		require.Equal(t, st.OperatorVersion, got.OperatorVersion)
		require.Equal(t, st.AllowedImages, got.AllowedImages)
	})

	t.Run("a missing site is a non-retryable unknown site error", func(t *testing.T) {
		t.Parallel()

		err := a.RecordSiteStatus(t.Context(), acct.ID, "gcp-2", st)
		appErr, ok := errors.AsType[*temporal.ApplicationError](err)
		require.True(t, ok, "want an application error, got %v", err)
		require.Equal(t, sitewf.ErrTypeUnknownSite, appErr.Type())
		require.True(t, appErr.NonRetryable())
	})
}
