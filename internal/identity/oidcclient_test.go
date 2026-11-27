package identity_test

import (
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func TestOIDCHTTPClientRefusesInternalDestinations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		url     string
		allowed []string
	}{
		{name: "IPv4 loopback", url: "https://127.0.0.1/"},
		{name: "a loopback hostname, checked once resolved", url: "https://localhost/"},
		{name: "RFC 1918 10/8", url: "https://10.0.0.1/"},
		{name: "RFC 1918 172.16/12", url: "https://172.16.0.1/"},
		{name: "RFC 1918 192.168/16", url: "https://192.168.1.1/"},
		{name: "link-local metadata address", url: "https://169.254.169.254/"},
		{name: "CGNAT 100.64/10", url: "https://100.64.0.1/"},
		{name: "IPv4 unspecified", url: "https://0.0.0.0/"},
		{name: "IPv6 loopback", url: "https://[::1]/"},
		{name: "IPv6 link-local", url: "https://[fe80::1]/"},
		{name: "IPv6 unique local", url: "https://[fc00::1]/"},
		{name: "IPv4-mapped IPv6 loopback", url: "https://[::ffff:127.0.0.1]/"},
		{name: "allowlisting another host doesn't help", url: "https://10.0.0.1/", allowed: []string{"devoidc.example"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			client := identity.NewOIDCHTTPClient(identity.OIDCClientConfig{AllowedPrivateHosts: tt.allowed})

			resp, err := client.Get(tt.url)
			if resp != nil {
				_ = resp.Body.Close()
			}

			require.ErrorIs(t, err, identity.ErrForbiddenDestination)
		})
	}
}

func TestOIDCHTTPClientAllowsAllowlistedHosts(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)
	host := hostOf(t, srv.URL)

	tests := []struct {
		name    string
		allowed []string
		wantErr error
	}{
		{name: "an allowlisted private host is reachable", allowed: []string{host}},
		{name: "the allowlist ignores case", allowed: []string{"LOCALHOST", host}},
		{name: "without the allowlist it's refused", wantErr: identity.ErrForbiddenDestination},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			client := identity.NewOIDCHTTPClient(identity.OIDCClientConfig{
				RootCAs:             serverPool(srv),
				AllowedPrivateHosts: tt.allowed,
			})

			resp, err := client.Get(srv.URL)
			if resp != nil {
				_ = resp.Body.Close()
			}

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, resp.StatusCode)
		})
	}
}

func TestOIDCHTTPClientRequiresHTTPS(t *testing.T) {
	t.Parallel()

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(plain.Close)
	redirector := httptest.NewTLSServer(http.RedirectHandler(plain.URL, http.StatusFound))
	t.Cleanup(redirector.Close)

	client := identity.NewOIDCHTTPClient(identity.OIDCClientConfig{
		RootCAs:             serverPool(redirector),
		AllowedPrivateHosts: []string{hostOf(t, plain.URL)},
	})

	tests := []struct {
		name    string
		url     string
		wantErr string
	}{
		{name: "a plain http request is refused", url: plain.URL, wantErr: "refusing non-https request"},
		{name: "a redirect to plain http is refused", url: redirector.URL, wantErr: "refusing redirect to non-https"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			resp, err := client.Get(tt.url)
			if resp != nil {
				_ = resp.Body.Close()
			}

			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// serverPool trusts srv's TLS certificate.
func serverPool(srv *httptest.Server) *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return pool
}

// hostOf returns rawURL's hostname, without the port.
func hostOf(t *testing.T, rawURL string) string {
	t.Helper()

	u, err := url.Parse(rawURL)
	require.NoError(t, err)
	return u.Hostname()
}

// proxyChildEnv marks the child process TestOIDCHTTPClientIgnoresEnvironmentProxies
// runs, which makes one request with HTTPS_PROXY set and reports nothing
// itself.
const proxyChildEnv = "TMPRL_OIDC_PROXY_CHILD"

func TestOIDCHTTPClientIgnoresEnvironmentProxies(t *testing.T) {
	if os.Getenv(proxyChildEnv) == "1" {
		// net/http reads HTTPS_PROXY once per process, so the parent runs
		// this in a fresh one. The proxy is on an allowlisted address, the
		// way an operator would allowlist an in-cluster proxy.
		client := identity.NewOIDCHTTPClient(identity.OIDCClientConfig{
			AllowedPrivateHosts: []string{"127.0.0.1", "oidc.example.test"},
		})
		resp, err := client.Get("https://oidc.example.test/")
		if resp != nil {
			_ = resp.Body.Close()
		}
		t.Logf("child request finished: %v", err)
		return
	}
	t.Parallel()

	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestOIDCHTTPClientIgnoresEnvironmentProxies$", "-test.v")
	cmd.Env = append(os.Environ(),
		proxyChildEnv+"=1",
		"HTTPS_PROXY="+proxy.URL, "https_proxy="+proxy.URL,
		"NO_PROXY=", "no_proxy=",
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "child: %s", out)
	require.Contains(t, string(out), "child request finished", "the child never made its request: %s", out)

	require.Zero(t, hits.Load(), "the request went through HTTPS_PROXY")
}

func TestIsInternalAddr(t *testing.T) {
	t.Parallel()

	tests := []struct {
		addr string
		want bool
	}{
		{addr: "127.0.0.1", want: true},
		{addr: "::1", want: true},
		{addr: "10.1.2.3", want: true},
		{addr: "172.16.0.1", want: true},
		{addr: "192.168.1.1", want: true},
		{addr: "169.254.169.254", want: true},
		{addr: "fe80::1", want: true},
		{addr: "fc00::1", want: true},
		{addr: "100.64.0.1", want: true},
		{addr: "0.0.0.0", want: true},
		{addr: "::", want: true},
		{addr: "224.0.0.1", want: true},
		{addr: "ff02::1", want: true},
		{addr: "::ffff:10.0.0.1", want: true},
		{addr: "8.8.8.8", want: false},
		{addr: "2606:4700::1111", want: false},
		{addr: "100.128.0.1", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tt.want, identity.IsInternalAddr(netip.MustParseAddr(tt.addr)))
		})
	}
}
