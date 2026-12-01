package auth_test

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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

	t.Run("Discover rejects a base URL with user info, a query, or a fragment", func(t *testing.T) {
		t.Parallel()
		url, client := serve(t, authhttp.Discovery{Issuer: "https://cp.example.com/auth", GRPCAddress: "cp.example.com:443"})

		for _, bad := range []string{
			strings.Replace(url, "https://", "https://user:pw@", 1),
			url + "?a=b",
			url + "#frag",
		} {
			_, err := auth.Discover(t.Context(), client, bad)
			require.ErrorContains(t, err, "without user info, query, or fragment", bad)
			require.NotContains(t, err.Error(), "pw", "the password isn't echoed")
		}
	})

	t.Run("Discover doesn't echo a base URL it can't parse", func(t *testing.T) {
		t.Parallel()
		_, client := serve(t, authhttp.Discovery{Issuer: "https://cp.example.com/auth", GRPCAddress: "cp.example.com:443"})

		for _, bad := range []string{
			"https://admin:hunter2@cp.example.com:bad",
			"https://admin:hunter2@cp example.com",
		} {
			_, err := auth.Discover(t.Context(), client, bad)
			require.ErrorContains(t, err, "control plane URL must be an https URL", bad)
			require.NotContains(t, err.Error(), "hunter2", "the password isn't echoed")
		}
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

	t.Run("redirects stay on https", func(t *testing.T) {
		t.Parallel()

		var plainHits atomic.Int32
		plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			plainHits.Add(1)
		}))
		t.Cleanup(plain.Close)

		srv := httptest.NewTLSServer(http.NewServeMux())
		srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/to-http":
				http.Redirect(w, r, plain.URL+"/landed", http.StatusFound)
			case "/to-https":
				http.Redirect(w, r, srv.URL+"/landed", http.StatusFound)
			default:
				_, _ = io.WriteString(w, "landed")
			}
		})
		t.Cleanup(srv.Close)

		caFile := filepath.Join(t.TempDir(), "ca.pem")
		block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		require.NoError(t, os.WriteFile(caFile, block, 0o600))
		client, err := auth.HTTPClient(caFile)
		require.NoError(t, err)

		resp, err := client.Get(srv.URL + "/to-https")
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, "landed", string(body))

		_, err = client.Get(srv.URL + "/to-http")
		require.ErrorContains(t, err, "refusing redirect to non-https URL")
		require.Zero(t, plainHits.Load())
	})

	t.Run("a CA file without certificates is an error", func(t *testing.T) {
		t.Parallel()
		caFile := filepath.Join(t.TempDir(), "ca.pem")
		require.NoError(t, os.WriteFile(caFile, []byte("not a certificate"), 0o600))

		_, err := auth.HTTPClient(caFile)
		require.ErrorContains(t, err, caFile)
	})
}
