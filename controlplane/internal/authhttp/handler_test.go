package authhttp_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/authhttp"
)

type (
	seen struct {
		Method string
		Path   string
		Query  string
	}

	fakeDex struct {
		*httptest.Server
		mu   sync.Mutex
		reqs []seen
	}
)

func (d *fakeDex) requests() []seen {
	d.mu.Lock()
	defer d.mu.Unlock()

	return append([]seen(nil), d.reqs...)
}

func newFakeDex(t *testing.T) *fakeDex {
	t.Helper()

	d := &fakeDex{}
	d.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.reqs = append(d.reqs, seen{r.Method, r.URL.Path, r.URL.RawQuery})
		d.mu.Unlock()
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(d.Close)

	return d
}

func newHandler(t *testing.T, d *fakeDex) http.Handler {
	t.Helper()

	u, err := url.Parse(d.URL + "/auth")
	require.NoError(t, err)

	h, err := authhttp.NewHandler(authhttp.Config{
		DexURL:    u,
		Transport: d.Client().Transport,
		Discovery: authhttp.Discovery{
			Issuer:      "https://cp.example.com:8444/auth",
			GRPCAddress: "cp.example.com:8443",
		},
		Logger: logr.Discard(),
	})
	require.NoError(t, err)

	return h
}

// do sends the raw request target so encoded paths reach the handler as a
// client would send them.
func do(h http.Handler, method, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

func TestHandler(t *testing.T) {
	t.Parallel()

	t.Run("login paths reach Dex unchanged", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			method, path, query string
		}{
			{http.MethodGet, "/auth/.well-known/openid-configuration", ""},
			{http.MethodGet, "/auth/keys", ""},
			{http.MethodGet, "/auth/auth", "client_id=acct-k3x9q"},
			{http.MethodGet, "/auth/auth/k3x9q.a8f2", ""},
			{http.MethodGet, "/auth/callback", "code=x&state=y"},
			{http.MethodGet, "/auth/callback/k3x9q.a8f2", ""},
			{http.MethodPost, "/auth/token", ""},
			{http.MethodGet, "/auth/static/main.css", ""},
			{http.MethodGet, "/auth/theme/logo.png", ""},
		}

		for _, tc := range tests {
			t.Run(tc.method+" "+tc.path, func(t *testing.T) {
				t.Parallel()

				d := newFakeDex(t)
				h := newHandler(t, d)

				target := tc.path
				if tc.query != "" {
					target += "?" + tc.query
				}
				rec := do(h, tc.method, target)

				require.Equal(t, http.StatusTeapot, rec.Code)
				require.Equal(t, []seen{{tc.method, tc.path, tc.query}}, d.requests())
			})
		}
	})

	t.Run("other paths are 404 and never reach Dex", func(t *testing.T) {
		t.Parallel()

		paths := []string{
			"/auth/userinfo",
			"/auth/token/introspect",
			"/auth/device/code",
			"/auth/healthz",
			"/auth/approval",
			"/api.Dex/ListConnectors",
			"/auth",
			"/",
			"/auth/static/../userinfo",
			"/auth/static/%2e%2e/userinfo",
			"/auth/keys%2F..",
		}

		for _, p := range paths {
			t.Run(p, func(t *testing.T) {
				t.Parallel()

				d := newFakeDex(t)
				h := newHandler(t, d)

				require.Equal(t, http.StatusNotFound, do(h, http.MethodGet, p).Code)
				require.Empty(t, d.requests())
			})
		}
	})

	t.Run("a disallowed method is 405", func(t *testing.T) {
		t.Parallel()

		d := newFakeDex(t)
		h := newHandler(t, d)

		require.Equal(t, http.StatusMethodNotAllowed, do(h, http.MethodDelete, "/auth/token").Code)
		require.Empty(t, d.requests())
	})

	t.Run("a request body over 64 KiB is 413 and never reaches Dex", func(t *testing.T) {
		t.Parallel()

		d := newFakeDex(t)
		h := newHandler(t, d)

		req := httptest.NewRequest(http.MethodPost, "/auth/token", strings.NewReader(strings.Repeat("a", 64*1024+1)))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
		require.Empty(t, d.requests())
	})

	t.Run("a chunked body over 64 KiB is 413", func(t *testing.T) {
		t.Parallel()

		d := newFakeDex(t)
		h := newHandler(t, d)

		req := httptest.NewRequest(http.MethodPost, "/auth/token", strings.NewReader(strings.Repeat("a", 64*1024+1)))
		req.ContentLength = -1
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
		require.NotContains(t, rec.Body.String(), "127.0.0.1")
	})

	t.Run("the discovery document reflects config", func(t *testing.T) {
		t.Parallel()

		d := newFakeDex(t)
		h := newHandler(t, d)

		rec := do(h, http.MethodGet, authhttp.DiscoveryPath)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "application/json", rec.Header().Get("Content-Type"))

		var got authhttp.Discovery
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Equal(t, authhttp.Discovery{
			Issuer:      "https://cp.example.com:8444/auth",
			GRPCAddress: "cp.example.com:8443",
		}, got)
		require.Empty(t, d.requests())

		require.Equal(t, http.StatusMethodNotAllowed, do(h, http.MethodPost, authhttp.DiscoveryPath).Code)
	})

	t.Run("Dex down is a 502", func(t *testing.T) {
		t.Parallel()

		d := newFakeDex(t)
		h := newHandler(t, d)
		d.Close()

		rec := do(h, http.MethodGet, "/auth/keys")

		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.NotContains(t, rec.Body.String(), "127.0.0.1")
	})
}

func TestNewHandler(t *testing.T) {
	t.Parallel()

	tests := map[string]struct{ raw, wantErr string }{
		"rejects a Dex URL without the issuer path": {"https://dex.example/", `path is "/", want "/auth"`},
		"rejects a Dex URL that isn't https":        {"http://dex.example/auth", "must be an https URL with a host"},
		"rejects a Dex URL with another path":       {"https://dex.example/dex", `path is "/dex", want "/auth"`},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			u, err := url.Parse(tc.raw)
			require.NoError(t, err)

			_, err = authhttp.NewHandler(authhttp.Config{DexURL: u})
			require.ErrorContains(t, err, tc.wantErr)
		})
	}

	t.Run("rejects a missing Dex URL", func(t *testing.T) {
		t.Parallel()

		_, err := authhttp.NewHandler(authhttp.Config{})
		require.ErrorContains(t, err, "the Dex URL is required")
	})
}
