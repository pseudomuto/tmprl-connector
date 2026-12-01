package auth_test

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/authhttp"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/auth"
)

func TestDiscover(t *testing.T) {
	t.Parallel()

	// serve starts a TLS server answering DiscoveryPath with doc, and
	// returns its URL and a client built by HTTPClient trusting it.
	serve := func(t *testing.T, doc authhttp.Discovery) (string, *http.Client) {
		t.Helper()

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != authhttp.DiscoveryPath {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(doc)
		}))
		t.Cleanup(srv.Close)

		caFile := filepath.Join(t.TempDir(), "ca.pem")
		block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		require.NoError(t, os.WriteFile(caFile, block, 0o600))

		client, err := auth.HTTPClient(caFile)
		require.NoError(t, err)

		return srv.URL, client
	}

	t.Run("Discover returns the document", func(t *testing.T) {
		t.Parallel()
		want := authhttp.Discovery{Issuer: "https://cp.example.com/auth", GRPCAddress: "cp.example.com:443"}
		url, client := serve(t, want)

		got, err := auth.Discover(t.Context(), client, url)
		require.NoError(t, err)
		require.Equal(t, want, got)
	})

	t.Run("Discover rejects an http base URL", func(t *testing.T) {
		t.Parallel()
		url, client := serve(t, authhttp.Discovery{Issuer: "https://cp.example.com/auth", GRPCAddress: "cp.example.com:443"})

		_, err := auth.Discover(t.Context(), client, strings.Replace(url, "https://", "http://", 1))
		require.ErrorContains(t, err, "https")
	})

	t.Run("Discover rejects a document with an http issuer", func(t *testing.T) {
		t.Parallel()
		url, client := serve(t, authhttp.Discovery{Issuer: "http://cp.example.com/auth", GRPCAddress: "cp.example.com:443"})

		_, err := auth.Discover(t.Context(), client, url)
		require.ErrorContains(t, err, "issuer")
	})

	t.Run("Discover rejects a document with a gRPC address that isn't host:port", func(t *testing.T) {
		t.Parallel()
		url, client := serve(t, authhttp.Discovery{Issuer: "https://cp.example.com/auth", GRPCAddress: "cp.example.com"})

		_, err := auth.Discover(t.Context(), client, url)
		require.ErrorContains(t, err, "grpcAddress")
	})
}

func TestHTTPClient(t *testing.T) {
	t.Parallel()

	t.Run("a CA file without certificates is an error", func(t *testing.T) {
		t.Parallel()
		caFile := filepath.Join(t.TempDir(), "ca.pem")
		require.NoError(t, os.WriteFile(caFile, []byte("not a certificate"), 0o600))

		_, err := auth.HTTPClient(caFile)
		require.ErrorContains(t, err, caFile)
	})
}
