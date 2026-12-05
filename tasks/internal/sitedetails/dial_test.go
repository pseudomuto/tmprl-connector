package sitedetails_test

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/tasks/internal/sitedetails"
)

func TestDialPrometheusToken(t *testing.T) {
	t.Parallel()

	t.Run("a redirect never carries the token to another server", func(t *testing.T) {
		t.Parallel()

		var leaked atomic.Int32
		plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			leaked.Add(1)
		}))
		t.Cleanup(plain.Close)

		prom := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "Bearer s3cret", r.Header.Get("Authorization"))
			http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusTemporaryRedirect)
		}))
		t.Cleanup(prom.Close)

		dir := t.TempDir()
		ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: prom.Certificate().Raw})
		require.NoError(t, os.WriteFile(filepath.Join(dir, "prometheus-ca.crt"), ca, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "prometheus-token"), []byte("s3cret"), 0o600))

		c, closer, err := sitedetails.Dial(t.Context(), sitedetails.Config{
			HostPort:       "127.0.0.1:1",
			CredentialsDir: dir,
			PrometheusURL:  prom.URL,
			Window:         time.Hour,
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = closer.Close() })

		_, _, err = c.Prometheus.Query(t.Context(), "up", time.Now())
		require.Error(t, err)
		require.Zero(t, leaked.Load())
	})
}

func TestDialAdmin(t *testing.T) {
	t.Parallel()

	t.Run("the collector can count nodes", func(t *testing.T) {
		t.Parallel()

		c, closer, err := sitedetails.Dial(t.Context(), sitedetails.Config{
			HostPort: "127.0.0.1:1",
			Window:   time.Hour,
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = closer.Close() })
		require.NotNil(t, c.Admin)
	})
}
